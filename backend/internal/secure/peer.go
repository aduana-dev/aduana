package secure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// peerSkew is how old a replica-to-replica request may be. Replicas share a clock source in
// practice, so this only needs to cover transit.
const peerSkew = time.Minute

// PeerToken authorizes one request from another replica. Only replicas hold the master
// key, so nothing else can mint one.
func (k *Keys) PeerToken(request string, now time.Time) string {
	ts := strconv.FormatInt(now.Unix(), 10)
	return ts + "." + k.peerMAC(ts, request)
}

// CheckPeerToken accepts a token minted for this request within the last minute.
func (k *Keys) CheckPeerToken(token, request string, now time.Time) bool {
	ts, mac, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(sec, 0)); d > peerSkew || d < -peerSkew {
		return false
	}
	return hmac.Equal([]byte(mac), []byte(k.peerMAC(ts, request)))
}

func (k *Keys) peerMAC(ts, request string) string {
	m := hmac.New(sha256.New, k.peer)
	m.Write([]byte(ts + "\n" + request))
	return hex.EncodeToString(m.Sum(nil))
}
