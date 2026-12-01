package main

import (
	"bytes"
	"testing"
)

// Vectors produced by the App's SpaceCrypto (Dart) with seed 1..32, Space key
// id "AAAAAAAAAAAAAAAAAAAAAA" and bytes 200, 199, ... 169.
func TestSpaceCryptoMatchesApp(t *testing.T) {
	seed := make([]byte, 32)
	want := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
		want[i] = byte(200 - i)
	}
	public, err := spacePublicKey(seed)
	if err != nil || public != "B6N8vBQgk8i3VdwbEOhstCY3StFqqFPtC9_AsrhtHHw" {
		t.Fatalf("public key %q %v", public, err)
	}
	envelope := obj{"v": 1, "kid": "AAAAAAAAAAAAAAAAAAAAAA", "epk": "W2nB89qp06c8ou6YbeaLNN2qhZVm5PgvdIZ6w9duHhk", "n": "aPsvo52KdduIQ0PM", "c": "psVVHlkj93IyrefZS5az6XmZLTAU1lBv1upUJz8k6gCOnV2RY96M26AqNgQzDdI_"}
	key, err := openSpaceEnvelope(envelope, seed, "space-1")
	if err != nil || key.ID != "AAAAAAAAAAAAAAAAAAAAAA" || !bytes.Equal(key.Bytes, want) {
		t.Fatalf("envelope %v %v", key, err)
	}
	if _, err = openSpaceEnvelope(envelope, seed, "space-2"); err == nil {
		t.Fatal("envelope opened for another Space")
	}
	sealed := obj{"v": 1, "kid": "AAAAAAAAAAAAAAAAAAAAAA", "n": "BFy97PZkmEILIri2", "c": "Oz2hOpJlQqm5rX0cr-ANoqrLUUFBmvGL4Q"}
	if clear, err := openSpaceSecret(key, sealed, "space-1", "abc-uuid"); err != nil || clear != "pässword" {
		t.Fatalf("secret %q %v", clear, err)
	}
	if _, err := openSpaceSecret(key, sealed, "space-1", "other"); err == nil {
		t.Fatal("secret opened for another source")
	}
	mine, err := sealSpaceSecret(key, "pässword", "space-1", "abc-uuid")
	if err != nil {
		t.Fatal(err)
	}
	if clear, err := openSpaceSecret(key, mine, "space-1", "abc-uuid"); err != nil || clear != "pässword" {
		t.Fatalf("round trip %q %v", clear, err)
	}
	if spaceSecretTag(key, "a", "s", "x") == spaceSecretTag(key, "b", "s", "x") {
		t.Fatal("tag ignores the secret")
	}
}
