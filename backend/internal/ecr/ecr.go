// Package ecr gets Amazon ECR registry tokens from an AWS access key. ECR has no fixed
// password: an access key buys a token that works for 12 hours. Requests are signed with
// AWS Signature Version 4, written out here so aduana doesn't need the AWS SDK.
package ecr

import (
	"aduana/backend/internal/outbound"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Username is what every ECR token signs in as.
const Username = "AWS"

var hostPattern = regexp.MustCompile(`^[0-9]{12}\.dkr\.ecr(-fips)?\.([a-z0-9-]+)\.amazonaws\.com(\.cn)?$`)

// Region reads the region from an ECR registry host, such as
// 123456789012.dkr.ecr.eu-west-1.amazonaws.com.
func Region(host string) (string, bool) {
	m := hostPattern.FindStringSubmatch(host)
	if m == nil {
		return "", false
	}
	return m[2], true
}

func endpoint(host, region string) string {
	if strings.HasSuffix(host, ".cn") {
		return "https://api.ecr." + region + ".amazonaws.com.cn/"
	}
	return "https://api.ecr." + region + ".amazonaws.com/"
}

// Token is a registry password and when it stops working.
type Token struct {
	Password  string
	ExpiresAt time.Time
}

// Client gets tokens. HTTP and Now may be replaced in tests.
type Client struct {
	HTTP *http.Client
	Now  func() time.Time
}

// GetToken exchanges an access key for a token for the registry at host.
func (c Client) GetToken(ctx context.Context, host, accessKey, secretKey string) (Token, error) {
	region, ok := Region(host)
	if !ok {
		return Token{}, errors.New("that isn't an Amazon ECR registry address, such as 123456789012.dkr.ecr.eu-west-1.amazonaws.com")
	}
	body := []byte("{}")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint(host, region), bytes.NewReader(body))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "AmazonEC2ContainerRegistry_V20150921.GetAuthorizationToken")
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	Sign(req, body, accessKey, secretKey, region, "ecr", now())
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second, Transport: outbound.Transport(nil, outbound.ECR)}
	}
	res, err := client.Do(req)
	if err != nil {
		return Token{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return Token{}, err
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Type    string `json:"__type"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Message == "" {
			e.Message = res.Status
		}
		return Token{}, fmt.Errorf("AWS refused the access key: %s", e.Message)
	}
	var out struct {
		AuthorizationData []struct {
			AuthorizationToken string  `json:"authorizationToken"`
			ExpiresAt          float64 `json:"expiresAt"`
		} `json:"authorizationData"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.AuthorizationData) == 0 {
		return Token{}, errors.New("AWS sent no registry token")
	}
	d := out.AuthorizationData[0]
	decoded, err := base64.StdEncoding.DecodeString(d.AuthorizationToken)
	if err != nil {
		return Token{}, err
	}
	user, password, ok := strings.Cut(string(decoded), ":")
	if !ok || user != Username {
		return Token{}, errors.New("AWS sent a registry token in an unexpected form")
	}
	sec := int64(d.ExpiresAt)
	return Token{Password: password, ExpiresAt: time.Unix(sec, 0)}, nil
}

// Sign adds AWS Signature Version 4 headers to a request whose path has no query string.
// It signs the host and every header already set.
func Sign(req *http.Request, body []byte, accessKey, secretKey, region, service string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	date := amzDate[:8]
	req.Header.Set("X-Amz-Date", amzDate)

	headers := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		headers[strings.ToLower(k)] = strings.TrimSpace(strings.Join(v, ","))
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, k := range names {
		canonicalHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, canonicalHeaders.String(), signedHeaders, hashHex(body)}, "\n")

	scope := date + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hashHex([]byte(canonical))
	key := hmacSHA256([]byte("AWS4"+secretKey), date)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", accessKey, scope, signedHeaders, signature))
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
