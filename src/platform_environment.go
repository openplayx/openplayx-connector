package main

import (
	"encoding/json"
	"errors"
	"os"
	"time"
)

const (
	platformProduction = "production"
	platformTest       = "test"
	platformTestOrigin = "https://api-local.openplayx.com"
)

type platformEnvironmentSelection struct {
	Schema      int    `json:"schemaVersion"`
	Environment string `json:"environment"`
}

func platformEnvironmentOrigin(environment string) (string, error) {
	switch environment {
	case platformProduction:
		return platformOrigin, nil
	case platformTest:
		return platformTestOrigin, nil
	default:
		return "", errors.New("invalid_platform_environment")
	}
}

func selectedPlatformEnvironment(store *Store) (string, error) {
	raw, err := os.ReadFile(store.file("platform-environment.json"))
	if os.IsNotExist(err) {
		return platformProduction, nil
	}
	var selection platformEnvironmentSelection
	if err != nil || json.Unmarshal(raw, &selection) != nil || selection.Schema != 1 {
		return "", errors.New("invalid_platform_environment_selection")
	}
	_, err = platformEnvironmentOrigin(selection.Environment)
	return selection.Environment, err
}

func platformStateFile(environment string) string {
	if environment == platformTest {
		return "platform-test.json"
	}
	return "platform.json"
}

func loadPlatformState(store *Store, environment string) (platformState, bool, error) {
	state := platformState{Schema: 1, Environment: environment}
	raw, err := os.ReadFile(store.file(platformStateFile(environment)))
	if os.IsNotExist(err) {
		return state, false, nil
	}
	if err != nil || json.Unmarshal(raw, &state) != nil || state.Schema != 1 {
		return state, true, errors.New("unsupported_platform_state")
	}
	// Legacy production files predate the environment field. A test file must
	// explicitly identify itself, so copying a legacy token cannot retarget it.
	var recorded struct {
		Environment string `json:"environment"`
	}
	if json.Unmarshal(raw, &recorded) != nil ||
		(recorded.Environment != environment && !(environment == platformProduction && recorded.Environment == "")) {
		return state, true, errors.New("platform_environment_mismatch")
	}
	state.Environment = environment
	return state, true, nil
}

func unboundPlatformTargets(targets []platformTarget) []platformTarget {
	result := []platformTarget{}
	ids := map[string]string{}
	for _, target := range targets {
		if target.Deleted {
			continue
		}
		previous := target.ID
		target.ID = tokenURLSafe(16)
		ids[previous] = target.ID
		target.ServiceID, target.Synced, target.Generation, target.Registration = "", false, 0, nil
		// Sealed for the previous Space and service; resealed after rebinding.
		target.SealedSecret, target.SecretTag = nil, ""
		// A new Space needs a new decision about what it may use.
		local := false
		target.Shared, target.Remote = &local, nil
		result = append(result, target)
	}
	for i := range result {
		result[i].WatchTargetID = ids[result[i].WatchTargetID]
		result[i].DownloadTargetID = ids[result[i].DownloadTargetID]
	}
	return result
}

// Caller holds p.mu and has stopped the current transport.
func (p *connectorPlatform) resetPlatformRuntime() {
	p.profile = nil
	p.gateway.routed(nil) // closes every way in to the services
	p.baseHash, p.planHash, p.fault = "", "", ""
	p.health = nil
	p.lastSync, p.lastProbe, p.reportedAt = time.Time{}, time.Time{}, time.Time{}
	p.reportedNode, p.reportFault = "", ""
}

func (p *connectorPlatform) switchEnvironment(environment string) error {
	origin, err := platformEnvironmentOrigin(environment)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.environment == environment {
		return nil
	}
	if err := p.save(); err != nil {
		return err
	}
	next, exists, err := loadPlatformState(p.store, environment)
	if err != nil {
		return err
	}
	if !exists {
		// Retain local addresses as drafts; no binding, service registration,
		// pending proof, revision, or transport identity crosses environments.
		next.Targets = unboundPlatformTargets(p.state.Targets)
	}
	if err := atomicWrite(p.store.file(platformStateFile(environment)), next); err != nil {
		return err
	}
	if err := p.runtime.Stop(); err != nil {
		return err
	}
	p.resetPlatformRuntime()
	if err := atomicWrite(p.store.file("platform-environment.json"), platformEnvironmentSelection{Schema: 1, Environment: environment}); err != nil {
		return err
	}
	p.state, p.environment, p.origin = next, environment, origin
	p.managedChanged()
	return nil
}
