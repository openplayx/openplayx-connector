package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"regexp"

	"golang.org/x/crypto/hkdf"
)

// Space end-to-end encryption, byte-compatible with the App's SpaceCrypto
// (openplayx lib/data/sync/space_crypto.dart). The Connector joins a Space the
// way a paired device does: it shows an X25519 public key in its QR code, the
// approving App seals the Space key to it, and the API only forwards the
// envelope. With the key the Connector seals service passwords exactly as App
// source sync does, so every device opens them with the same code.

type spaceKey struct {
	ID    string `json:"kid"`
	Bytes []byte `json:"k"`
}

var b64 = base64.RawURLEncoding
var spaceKeyID = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

func spaceDerive(secret []byte, info string, salt []byte) []byte {
	out := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, secret, salt, []byte(info)), out); err != nil {
		panic(err)
	}
	return out
}

func spaceSeal(key, clear []byte, aad string) (obj, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	return obj{"n": b64.EncodeToString(nonce), "c": b64.EncodeToString(gcm.Seal(nil, nonce, clear, []byte(aad)))}, nil
}

func spaceOpen(key []byte, sealed obj, aad string) ([]byte, error) {
	nonce, err := b64.DecodeString(stringValue(sealed["n"]))
	if err != nil || len(nonce) != 12 {
		return nil, errors.New("invalid_sealed_value")
	}
	box, err := b64.DecodeString(stringValue(sealed["c"]))
	if err != nil || len(box) < 16 {
		return nil, errors.New("invalid_sealed_value")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	clear, err := gcm.Open(nil, nonce, box, []byte(aad))
	if err != nil {
		return nil, errors.New("invalid_sealed_value")
	}
	return clear, nil
}

func spaceKeyAAD(space, kid string) string { return "opx-space-key-v1|" + space + "|" + kid }

// newSpacePairingKey returns an X25519 seed and its public key for the QR code.
func newSpacePairingKey() (seed []byte, public string, err error) {
	seed = make([]byte, 32)
	if _, err = rand.Read(seed); err != nil {
		return nil, "", err
	}
	public, err = spacePublicKey(seed)
	return seed, public, err
}

func spacePublicKey(seed []byte) (string, error) {
	private, err := ecdh.X25519().NewPrivateKey(seed)
	if err != nil {
		return "", err
	}
	return b64.EncodeToString(private.PublicKey().Bytes()), nil
}

// openSpaceEnvelope opens SpaceCrypto.envelope(key, publicKey(seed), space).
func openSpaceEnvelope(envelope obj, seed []byte, space string) (*spaceKey, error) {
	bad := errors.New("invalid_key_envelope")
	kid := stringValue(envelope["kid"])
	if v, _ := intValue(envelope["v"]); v != 1 || !spaceKeyID.MatchString(kid) || space == "" {
		return nil, bad
	}
	sender, err := b64.DecodeString(stringValue(envelope["epk"]))
	if err != nil || len(sender) != 32 {
		return nil, bad
	}
	private, err := ecdh.X25519().NewPrivateKey(seed)
	if err != nil {
		return nil, bad
	}
	peer, err := ecdh.X25519().NewPublicKey(sender)
	if err != nil {
		return nil, bad
	}
	shared, err := private.ECDH(peer)
	if err != nil {
		return nil, bad
	}
	recipient := private.PublicKey().Bytes()
	wrap := spaceDerive(shared, "opx-pairing-wrap-v1", append(append([]byte{}, sender...), recipient...))
	key, err := spaceOpen(wrap, envelope, spaceKeyAAD(space, kid))
	if err != nil || len(key) != 32 {
		return nil, bad
	}
	return &spaceKey{ID: kid, Bytes: key}, nil
}

func spaceSecretAAD(space, source string) string {
	return "opx-source-secret-v1|" + space + "|" + source
}

// sealSpaceSecret matches SpaceCrypto.sealSecret: {v, kid, n, c}.
func sealSpaceSecret(key *spaceKey, secret, space, source string) (obj, error) {
	sealed, err := spaceSeal(spaceDerive(key.Bytes, "opx-source-secret-v1", nil), []byte(secret), spaceSecretAAD(space, source))
	if err != nil {
		return nil, err
	}
	sealed["v"] = 1
	sealed["kid"] = key.ID
	return sealed, nil
}

// openSpaceSecret matches SpaceCrypto.openSecret (used by tests and checks).
func openSpaceSecret(key *spaceKey, sealed obj, space, source string) (string, error) {
	if stringValue(sealed["kid"]) != key.ID {
		return "", errors.New("space_key_mismatch")
	}
	clear, err := spaceOpen(spaceDerive(key.Bytes, "opx-source-secret-v1", nil), sealed, spaceSecretAAD(space, source))
	return string(clear), err
}

// spaceSecretTag identifies what a sealed value was made from without
// revealing it, so an unchanged password is not re-sealed on every sync.
func spaceSecretTag(key *spaceKey, secret, space, source string) string {
	mac := hmac.New(sha256.New, spaceDerive(key.Bytes, "opx-connector-secret-tag-v1", nil))
	mac.Write([]byte(key.ID + "\x00" + space + "\x00" + source + "\x00" + secret))
	return b64.EncodeToString(mac.Sum(nil))
}
