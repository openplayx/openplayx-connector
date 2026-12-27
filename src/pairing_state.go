package main

// The life of a pairing code, for binding this Connector and for asking a
// Space device for the end-to-end key. The proof and the private key of a code
// are deleted as soon as it is used, cancelled, refused or out of time.
import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	pairingBind     = "bind"
	pairingSpaceKey = "space_key"
	pairingLifetime = 10 * time.Minute
	// The API rounds and stores its own end of a code, so an answer this close
	// to ours still means "expired".
	pairingMargin = 3 * time.Second
)

func init() {
	platformAction("POST /api/platform/bind", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		renew, _ := data["renew"].(bool)
		return nil, p.beginPairing(r.Context(), stringValue(data["name"]), renew)
	})
	platformAction("POST /api/platform/space-key", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		renew, _ := data["renew"].(bool)
		return nil, p.beginSpaceKey(r.Context(), renew)
	})
	platformAction("POST /api/platform/pairing/cancel", func(p *connectorPlatform, r *http.Request, data obj) (any, error) {
		return nil, p.cancelPairing()
	})
}

// pairingView adds the state of the current pairing code. Caller holds p.mu.
//
// "rejected" means that the platform refused the code before its time was up.
// The API gives no closer reason.
func (p *connectorPlatform) pairingView(result obj) {
	purpose, proof, expires := pairingBind, p.state.Proof, p.state.ExpiresAt
	if p.state.MachineToken != "" {
		purpose, proof, expires = pairingSpaceKey, p.state.KeyProof, p.state.KeyExpiresAt
	}
	pairing := obj{"state": "none", "expiresAt": nil, "purpose": nil}
	switch {
	case proof != "" && time.Now().Before(expires):
		pairing = obj{"state": "waiting", "expiresAt": expires, "purpose": purpose}
	case proof != "":
		pairing = obj{"state": "expired", "expiresAt": nil, "purpose": purpose}
	case p.pairingEnd != "":
		// An end belongs to one purpose and environment; both can change since.
		if state, ok := strings.CutSuffix(p.pairingEnd, " "+purpose+" "+p.environment); ok {
			pairing = obj{"state": state, "expiresAt": nil, "purpose": purpose}
		}
	}
	result["pairing"] = pairing
}

// endPairing forgets a code with its proof and private key. state is "" after
// success or a cancel, otherwise "expired" or "rejected". Caller holds p.mu.
func (p *connectorPlatform) endPairing(purpose, state string) error {
	if purpose == pairingSpaceKey {
		p.state.KeyProof, p.state.KeyCode, p.state.KeyExpiresAt = "", "", time.Time{}
	} else {
		p.state.Proof, p.state.Code, p.state.Enrollment, p.state.ExpiresAt = "", "", "", time.Time{}
	}
	p.state.PairingSeed = nil
	p.pairingEnd = ""
	if state != "" {
		p.pairingEnd = state + " " + purpose + " " + p.environment
	}
	return p.save()
}

// refusedPairing tells what an invalid_challenge answer means: the API uses
// it for expired, withdrawn and already used codes alike.
func refusedPairing(expires time.Time) string {
	if time.Now().Add(pairingMargin).Before(expires) {
		return "rejected"
	}
	return "expired"
}

// beginPairing shows a new binding code, or keeps the one that is waiting
// unless renew is set.
func (p *connectorPlatform) beginPairing(ctx context.Context, name string, renew bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.MachineToken != "" {
		return errors.New("connector_already_bound")
	}
	if !renew && p.state.Proof != "" && time.Now().Before(p.state.ExpiresAt) {
		return nil
	}
	if name = strings.TrimSpace(name); name == "" && renew {
		name = p.state.ConnectorName
	}
	if name == "" || len(name) > 128 {
		return errors.New("invalid_name")
	}
	previous := p.state.Proof
	code, err := p.requestPairing(ctx, "/connector/bindings", obj{"name": name})
	if err != nil {
		return err
	}
	if p.state.Proof != "" && p.state.Proof != previous || p.state.MachineToken != "" {
		return nil // an enrollment file arrived, or the old code was approved
	}
	p.state.PairingSeed, p.state.Proof, p.state.Code, p.state.ExpiresAt = code.seed, code.proof, code.user, code.expires
	p.state.Enrollment, p.state.ConnectorName, p.pairingEnd = "", name, ""
	return p.save()
}

// beginSpaceKey does the same for the Space key of a bound Connector.
func (p *connectorPlatform) beginSpaceKey(ctx context.Context, renew bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.MachineToken == "" {
		return errors.New("connector_not_bound")
	}
	if !renew && p.state.KeyProof != "" && time.Now().Before(p.state.KeyExpiresAt) {
		return nil
	}
	key := p.state.SpaceKey
	code, err := p.requestPairing(ctx, "/connector/space-key/requests", obj{})
	if err != nil {
		return err
	}
	if p.state.SpaceKey != key {
		return nil // the old code was approved meanwhile
	}
	p.state.PairingSeed, p.state.KeyProof, p.state.KeyCode, p.state.KeyExpiresAt = code.seed, code.proof, code.user, code.expires
	p.pairingEnd = ""
	return p.save()
}

type pairingCode struct {
	seed        []byte
	proof, user string
	expires     time.Time
}

// requestPairing asks the API for a code; the saved one is not touched, so it
// stays usable when this fails. The caller holds p.mu, which is released
// during the request to keep the page readable.
func (p *connectorPlatform) requestPairing(ctx context.Context, path string, body obj) (pairingCode, error) {
	seed, _, err := newSpacePairingKey()
	if err != nil {
		return pairingCode{}, err
	}
	token, expires := p.state.MachineToken, time.Now().Add(pairingLifetime)
	p.mu.Unlock()
	result, _, err := p.request(ctx, path, token, body, "")
	p.mu.Lock()
	if err != nil {
		return pairingCode{}, err
	}
	code := pairingCode{seed, stringValue(result["proof"]), stringValue(result["userCode"]), expires}
	if code.proof == "" || code.user == "" {
		return code, errors.New("platform_invalid_response")
	}
	return code, nil
}

// cancelPairing stops waiting. The API has no way to withdraw a code: it runs
// out there within ten minutes, and nothing here can claim it any more.
func (p *connectorPlatform) cancelPairing() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	purpose := pairingBind
	if p.state.MachineToken != "" {
		purpose = pairingSpaceKey
	}
	return p.endPairing(purpose, "")
}

// expirePairing drops a code that ran out. Caller holds p.mu.
func (p *connectorPlatform) expirePairing() {
	now := time.Now()
	if p.state.MachineToken == "" {
		if p.state.Proof != "" && !now.Before(p.state.ExpiresAt) {
			_ = p.endPairing(pairingBind, "expired")
		} else if p.state.Code == "" && p.state.PairingSeed != nil {
			// An enrollment file replaced a code: it needs no key pair.
			p.state.PairingSeed = nil
			_ = p.save()
		}
	} else if p.state.KeyProof != "" && !now.Before(p.state.KeyExpiresAt) {
		_ = p.endPairing(pairingSpaceKey, "expired")
	}
}

// pollSpaceKey claims a pending key request and remembers how it ended.
// Caller holds p.mu.
func (p *connectorPlatform) pollSpaceKey(ctx context.Context) {
	if p.state.KeyProof == "" {
		return
	}
	expires, key := p.state.KeyExpiresAt, p.state.SpaceKey
	p.claimSpaceKey(ctx)
	if p.state.KeyProof != "" {
		return
	}
	state := ""
	if p.state.SpaceKey == key {
		state = refusedPairing(expires)
	}
	_ = p.endPairing(pairingSpaceKey, state)
}
