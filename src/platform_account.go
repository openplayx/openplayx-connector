package main

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
)

// Media accounts of published services, and the Space key that seals their
// passwords. The descriptor's "connection" mirrors App source sync:
// {username, domain, secret} with the secret sealed by SpaceCrypto.

type platformAccount struct {
	Username string
	Domain   string
	// Password is nil to keep the saved one, otherwise its new value.
	Password *string
}

func accountFromRequest(data obj) (platformAccount, error) {
	account := platformAccount{Username: stringValue(data["username"]), Domain: stringValue(data["domain"])}
	if raw, ok := data["password"]; ok && raw != nil {
		text, ok := raw.(string)
		if !ok {
			return account, errors.New("invalid_account")
		}
		account.Password = &text
	}
	for _, value := range []string{account.Username, account.Domain} {
		if len(value) > 256 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return account, errors.New("invalid_account")
		}
	}
	if account.Password != nil && len(*account.Password) > 1024 {
		return account, errors.New("invalid_account")
	}
	return account, nil
}

// apply stores the account on a target. A password belongs to a username:
// clearing the username (guest access) or using a type without an App source
// removes the whole account. Plex and MCP servers sign in with a token only
// (X-Plex-Token, MCP bearer token), kept in Password with an empty username.
func (a platformAccount) apply(target *platformTarget) {
	if a.Password != nil {
		target.Password = *a.Password
	}
	target.Username, target.Domain = a.Username, a.Domain
	if target.Type != "smb" {
		target.Domain = ""
	}
	if tokenOnly(target.Type) {
		target.Username = ""
	}
	if !target.hasAccount() {
		target.Username, target.Domain, target.Password = "", "", ""
	}
	if target.Password == "" {
		target.SealedSecret, target.SecretTag = nil, ""
	}
}

func (t platformTarget) hasAccount() bool {
	switch t.Type {
	case "other_tcp":
		return false
	case "plex", "mcp":
		return t.Password != ""
	}
	return t.Username != ""
}

func tokenOnly(kind string) bool { return kind == "plex" || kind == "mcp" }

func serviceUUID(serviceID string) string {
	return strings.ToLower(strings.TrimPrefix(serviceID, "service_"))
}

// sealTarget keeps target.SealedSecret current for the Space key and service
// identity. Caller holds p.mu. AES-GCM nonces are random, so an unchanged
// password keeps its sealed value instead of producing a new one each sync.
func (p *connectorPlatform) sealTarget(target *platformTarget) error {
	key, space := p.state.SpaceKey, p.state.SpaceID
	if key == nil || space == "" || target.Password == "" || target.ServiceID == "" {
		target.SealedSecret, target.SecretTag = nil, ""
		return nil
	}
	source := serviceUUID(target.ServiceID)
	tag := spaceSecretTag(key, target.Password, space, source)
	if tag == target.SecretTag && target.SealedSecret != nil {
		return nil
	}
	sealed, err := sealSpaceSecret(key, target.Password, space, source)
	if err != nil {
		return err
	}
	target.SealedSecret, target.SecretTag = sealed, tag
	return nil
}

// publishedDescriptor is the source descriptor sent to the API: the user's
// application metadata plus the account, in the API's normalized form.
func (t platformTarget) publishedDescriptor() obj {
	descriptor := cloneDescriptor(t.SourceDescriptor)
	if !t.hasAccount() {
		return descriptor
	}
	if descriptor == nil {
		application := obj{"scheme": "http", "basePath": ""}
		if t.Type == "smb" || t.Type == "sftp" {
			application = obj{"scheme": t.Type}
		}
		descriptor = obj{"schemaVersion": 1, "kind": t.Type, "application": application}
	}
	connection := obj{"username": t.Username}
	if t.Domain != "" {
		connection["domain"] = t.Domain
	}
	if t.SealedSecret != nil {
		connection["secret"] = cloneObj(t.SealedSecret)
	}
	descriptor["connection"] = connection
	return descriptor
}

// targetViews never returns a password to the browser.
func (p *connectorPlatform) targetViews() []obj {
	views := []obj{}
	for _, t := range p.state.Targets {
		view := obj{"id": t.ID, "name": t.Name, "type": t.Type, "host": t.Host, "port": t.Port, "synced": t.Synced,
			"disabled": t.Disabled, "deleted": t.Deleted, "serviceId": t.ServiceID, "sourceDescriptor": cloneDescriptor(t.SourceDescriptor),
			"username": t.Username, "domain": t.Domain, "hasPassword": t.Password != "", "passwordSynced": t.SealedSecret != nil,
			"categories": t.categories(), "customCategories": t.Categories, "watchTargetId": t.WatchTargetID, "watchPath": t.WatchPath}
		views = append(views, view)
	}
	return views
}

// requestSpaceKey starts a key request for an already bound Connector.
func (p *connectorPlatform) requestSpaceKey(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.MachineToken == "" {
		return errors.New("connector_not_bound")
	}
	if p.state.KeyProof != "" && time.Now().Before(p.state.KeyExpiresAt) {
		return nil
	}
	seed, _, err := newSpacePairingKey()
	if err != nil {
		return err
	}
	result, _, err := p.request(ctx, "/connector/space-key/requests", p.state.MachineToken, obj{}, "")
	if err != nil {
		return err
	}
	p.state.PairingSeed, p.state.KeyProof, p.state.KeyCode = seed, stringValue(result["proof"]), stringValue(result["userCode"])
	p.state.KeyExpiresAt = time.Now().Add(10 * time.Minute)
	return p.save()
}

// claimSpaceKey polls a pending key request. Caller holds p.mu.
func (p *connectorPlatform) claimSpaceKey(ctx context.Context) {
	if p.state.KeyProof == "" {
		return
	}
	reset := func() {
		p.state.KeyProof, p.state.KeyCode, p.state.PairingSeed = "", "", nil
		_ = p.save()
	}
	if time.Now().After(p.state.KeyExpiresAt) {
		reset()
		return
	}
	result, status, err := p.request(ctx, "/connector/space-key/claim", p.state.MachineToken, obj{"proof": p.state.KeyProof}, "")
	if err != nil {
		if err.Error() == "invalid_challenge" {
			reset()
		}
		return
	}
	if status == 202 {
		return
	}
	envelope, _ := result["keyEnvelope"].(map[string]any)
	if stringValue(result["spaceId"]) == p.state.SpaceID {
		if key, err := openSpaceEnvelope(envelope, p.state.PairingSeed, p.state.SpaceID); err == nil {
			p.state.SpaceKey = key
		} else {
			p.fault = "space_key_invalid"
		}
	}
	reset()
}
