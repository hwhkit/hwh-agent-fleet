package proto

import (
	"crypto/ed25519"
	"encoding/base64"
	"time"
)

// VerifyAuthSignature checks hello.auth.sig against the node's enrolled public
// key (both base64url, no padding). See docs/protocol.md §3.
func VerifyAuthSignature(pubKey, sig, nonce, nodeID string, hubTime time.Time) bool {
	pk, err := base64.RawURLEncoding.DecodeString(pubKey)
	if err != nil || len(pk) != ed25519.PublicKeySize {
		return false
	}
	s, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	return ed25519.Verify(pk, AuthSigningPayload(nonce, nodeID, hubTime), s)
}
