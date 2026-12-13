package proto

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strconv"
	"time"
)

// Operator login uses SCRAM-SHA-256 (RFC 5802 / RFC 7677) carried over JSON
// (V0.6). The password never leaves the browser and the hub never stores it:
//
//	1. POST /v1/api/login/challenge {username, client_nonce}
//	   -> {challenge_id, nonce, salt, iterations}
//	2. The client derives SaltedPassword = PBKDF2-HMAC-SHA256(password, salt,
//	   iterations) and sends ClientProof = ClientKey XOR HMAC(StoredKey,
//	   AuthMessage) to POST /v1/api/login {username, challenge_id, client_proof}.
//	3. The hub checks SHA256(ClientProof XOR HMAC(StoredKey, AuthMessage)) ==
//	   StoredKey and answers with a login token plus ServerSignature =
//	   HMAC(ServerKey, AuthMessage), which proves to the client that the hub
//	   holds the verifier.
//
// A challenge is single use and expires after LoginChallengeTTL, so a
// captured exchange cannot be replayed. The hub stores only (salt,
// iterations, StoredKey, ServerKey); a stolen database does not let anyone
// sign in. TLS is still required: SCRAM protects the password, not the
// session token that comes back.

const (
	ScramMechanism    = "SCRAM-SHA-256"
	ScramIterations   = 600_000 // OWASP 2023 guidance for PBKDF2-HMAC-SHA256
	LoginChallengeTTL = 60 * time.Second
)

// ScramB64 is the encoding of every binary SCRAM field on the wire
// (standard alphabet with padding, i.e. what the browser's btoa/atob use).
var ScramB64 = base64.StdEncoding

// LoginChallengeRequest is POST /v1/api/login/challenge.
type LoginChallengeRequest struct {
	Username    string `json:"username"`
	ClientNonce string `json:"client_nonce"` // 16-64 chars of [A-Za-z0-9_-]
}

// LoginChallenge is the hub's answer. Unknown usernames get a plausible
// challenge too, so the response does not reveal which accounts exist.
type LoginChallenge struct {
	Mechanism   string    `json:"mechanism"`
	ChallengeID string    `json:"challenge_id"`
	Nonce       string    `json:"nonce"` // client nonce + server nonce
	Salt        string    `json:"salt"`  // ScramB64
	Iterations  int       `json:"iterations"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// LoginRequest is POST /v1/api/login: the proof for one challenge.
type LoginRequest struct {
	Username    string `json:"username"`
	ChallengeID string `json:"challenge_id"`
	ClientProof string `json:"client_proof"` // ScramB64
}

// LoginResponse carries a bearer token that expires; use it like an admin
// token. POST /v1/api/logout revokes it. The client should compare
// ServerSignature with its own value before trusting the hub.
type LoginResponse struct {
	Token           string    `json:"token"`
	Username        string    `json:"username"`
	ExpiresAt       time.Time `json:"expires_at"`
	ServerSignature string    `json:"server_signature,omitempty"` // ScramB64
}

// ValidScramNonce reports whether a client nonce is acceptable.
func ValidScramNonce(n string) bool {
	if len(n) < 16 || len(n) > 64 {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// ScramAuthMessage binds every value of one exchange; both sides sign it.
func ScramAuthMessage(username, nonce, saltB64 string, iterations int) string {
	return "n=" + username + ",r=" + nonce + ",s=" + saltB64 + ",i=" + strconv.Itoa(iterations)
}

// ScramKeys derives the verifier pair from a password. The hub stores the
// result; clients use it to build a proof.
func ScramKeys(password string, salt []byte, iterations int) (clientKey, storedKey, serverKey []byte, err error) {
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return nil, nil, nil, err
	}
	clientKey, storedKey, serverKey = ScramKeysFromSalted(salted)
	return clientKey, storedKey, serverKey, nil
}

// ScramKeysFromSalted derives the keys from SaltedPassword.
func ScramKeysFromSalted(salted []byte) (clientKey, storedKey, serverKey []byte) {
	clientKey = hmacSHA256(salted, []byte("Client Key"))
	sk := sha256.Sum256(clientKey)
	return clientKey, sk[:], hmacSHA256(salted, []byte("Server Key"))
}

// ScramClientProof is what a client sends for authMessage.
func ScramClientProof(clientKey, storedKey []byte, authMessage string) []byte {
	return xorBytes(clientKey, hmacSHA256(storedKey, []byte(authMessage)))
}

// ScramServerSignature is what the hub returns for authMessage.
func ScramServerSignature(serverKey []byte, authMessage string) []byte {
	return hmacSHA256(serverKey, []byte(authMessage))
}

// ScramVerifyProof checks a client proof against the stored key in
// constant time.
func ScramVerifyProof(storedKey []byte, authMessage string, proof []byte) bool {
	if len(proof) != sha256.Size || len(storedKey) != sha256.Size {
		return false
	}
	clientKey := xorBytes(proof, hmacSHA256(storedKey, []byte(authMessage)))
	got := sha256.Sum256(clientKey)
	return subtle.ConstantTimeCompare(got[:], storedKey) == 1
}

func hmacSHA256(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

func xorBytes(a, b []byte) []byte {
	out := make([]byte, len(a))
	for i := range a {
		out[i] = a[i] ^ b[i]
	}
	return out
}

// ScramProve is the client side of step 2: it returns the proof to send and
// the server signature to expect back.
func ScramProve(username, password string, ch LoginChallenge) (proof, serverSig []byte, err error) {
	salt, err := ScramB64.DecodeString(ch.Salt)
	if err != nil {
		return nil, nil, err
	}
	clientKey, storedKey, serverKey, err := ScramKeys(password, salt, ch.Iterations)
	if err != nil {
		return nil, nil, err
	}
	am := ScramAuthMessage(username, ch.Nonce, ch.Salt, ch.Iterations)
	return ScramClientProof(clientKey, storedKey, am), ScramServerSignature(serverKey, am), nil
}
