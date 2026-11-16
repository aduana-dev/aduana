package ecr

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The "get-vanilla" case from the AWS Signature Version 4 test suite.
func TestSignMatchesTheAWSTestSuite(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	now := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	Sign(req, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "service", now)
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGetToken(t *testing.T) {
	token := base64.StdEncoding.EncodeToString([]byte("AWS:registry-password"))
	var seen *http.Request
	c := Client{HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		seen = r
		body := `{"authorizationData":[{"authorizationToken":"` + token + `","expiresAt":1.7637e9,"proxyEndpoint":"https://x"}]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}}
	got, err := c.GetToken(context.Background(), "123456789012.dkr.ecr.eu-west-1.amazonaws.com", "AKIA0000000000000000", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != "registry-password" || got.ExpiresAt.Unix() != 1763700000 {
		t.Fatalf("token: %+v", got)
	}
	if seen.URL.String() != "https://api.ecr.eu-west-1.amazonaws.com/" || !strings.Contains(seen.Header.Get("Authorization"), "/eu-west-1/ecr/aws4_request") {
		t.Fatalf("request: %s %s", seen.URL, seen.Header.Get("Authorization"))
	}

	if _, err := c.GetToken(context.Background(), "ghcr.io", "a", "b"); err == nil {
		t.Fatal("accepted a host that isn't ECR")
	}
}

func TestRefusedKeyIsReadable(t *testing.T) {
	c := Client{HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		body := `{"__type":"UnrecognizedClientException","message":"The security token included in the request is invalid."}`
		return &http.Response{StatusCode: 400, Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}}
	_, err := c.GetToken(context.Background(), "123456789012.dkr.ecr.us-east-1.amazonaws.com", "a", "b")
	if err == nil || !strings.Contains(err.Error(), "security token included in the request is invalid") {
		t.Fatalf("error: %v", err)
	}
}
