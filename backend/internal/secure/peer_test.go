package secure

import (
	"testing"
	"time"
)

func TestPeerTokens(t *testing.T) {
	a, _ := NewKeys(make([]byte, 32))
	other := make([]byte, 32)
	other[0] = 1
	b, _ := NewKeys(other)
	now := time.Now()
	tok := a.PeerToken("GET /x?y", now)
	if !a.CheckPeerToken(tok, "GET /x?y", now.Add(30*time.Second)) {
		t.Fatal("fresh token refused")
	}
	if a.CheckPeerToken(tok, "GET /x?z", now) {
		t.Fatal("token accepted for another request")
	}
	if a.CheckPeerToken(tok, "GET /x?y", now.Add(2*time.Minute)) {
		t.Fatal("stale token accepted")
	}
	if b.CheckPeerToken(tok, "GET /x?y", now) {
		t.Fatal("token from another master key accepted")
	}
}
