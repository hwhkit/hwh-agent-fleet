package proto

import (
	"bytes"
	"testing"
)

// RFC 7677 §3 test vector (SCRAM-SHA-256, user "user", password "pencil").
func TestScramRFC7677(t *testing.T) {
	salt, _ := ScramB64.DecodeString("W22ZaJ0SNY7soEsUEjb6gQ==")
	ck, stored, server, err := ScramKeys("pencil", salt, 4096)
	if err != nil {
		t.Fatal(err)
	}
	const am = "n=user,r=rOprNGfwEbeRWgbNEkqO," +
		"r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096," +
		"c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"
	proof := ScramClientProof(ck, stored, am)
	if got := ScramB64.EncodeToString(proof); got != "dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=" {
		t.Fatalf("client proof %s", got)
	}
	if got := ScramB64.EncodeToString(ScramServerSignature(server, am)); got != "6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=" {
		t.Fatalf("server signature %s", got)
	}
	if !ScramVerifyProof(stored, am, proof) {
		t.Fatal("RFC proof refused")
	}
}

func TestScramRoundTrip(t *testing.T) {
	salt := []byte("0123456789abcdef")
	_, stored, server, _ := ScramKeys("correct horse", salt, 1000)
	ch := LoginChallenge{Nonce: "clientnonce000000serverpart", Salt: ScramB64.EncodeToString(salt), Iterations: 1000}
	am := ScramAuthMessage("ops", ch.Nonce, ch.Salt, ch.Iterations)

	proof, wantSig, err := ScramProve("ops", "correct horse", ch)
	if err != nil {
		t.Fatal(err)
	}
	if !ScramVerifyProof(stored, am, proof) {
		t.Fatal("valid proof refused")
	}
	if !bytes.Equal(wantSig, ScramServerSignature(server, am)) {
		t.Fatal("server signature mismatch")
	}
	bad, _, _ := ScramProve("ops", "wrong horse", ch)
	if ScramVerifyProof(stored, am, bad) {
		t.Fatal("wrong password accepted")
	}
	// A proof is bound to its nonce: replaying it on another challenge fails.
	if ScramVerifyProof(stored, ScramAuthMessage("ops", "othernonce00000000x", ch.Salt, 1000), proof) {
		t.Fatal("proof replayed on another challenge")
	}
	if ValidScramNonce("short") || ValidScramNonce("has,comma-xxxxxxxxxx") || !ValidScramNonce("abcdefghijklmnop_-09") {
		t.Fatal("nonce validation")
	}
}
