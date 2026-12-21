package policy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/utkuozdemir/kapi/internal/config"
)

const (
	// PortalMetricsClientLabel is the bounded Prometheus client label used for all
	// portal-created runtime API keys. Activity records keep the real client ID.
	PortalMetricsClientLabel = "_portal"

	apiKeyPrefix      = "kapi_"
	apiKeyRandBytes   = 32
	apiKeyPrefixChars = 13 // "kapi_" + first 8 base64url chars
	maxAPIKeyNameLen  = 64
	clientIDRandBytes = 4
)

var (
	// ErrAPIKeysDisabled reports that policy.max_user_api_keys is zero.
	ErrAPIKeysDisabled = errors.New("self-service API keys are disabled")
	// ErrAPIKeyLimitReached reports that the user already holds max_user_api_keys runtime keys.
	ErrAPIKeyLimitReached = errors.New("API key limit reached")
	// ErrUnknownAPIKey reports that the runtime API key client does not exist or belongs to another user.
	ErrUnknownAPIKey = errors.New("API key not found")
	// ErrInvalidAPIKeyName reports that the requested API key label is empty or too long.
	ErrInvalidAPIKeyName = errors.New("API key name must be 1 to 64 characters")
)

// RuntimeClient holds a persisted, runtime-created inference API key Client in state.yaml.
// The plaintext secret is returned once on creation and never stored.
type RuntimeClient struct {
	User      string    `yaml:"user"`
	Name      string    `yaml:"name"`
	Prefix    string    `yaml:"prefix"`
	KeySHA256 string    `yaml:"key_sha256"`
	CreatedAt time.Time `yaml:"created_at"`
}

// ClientKeySummary exposes non-secret display metadata for a runtime-created API key Client.
type ClientKeySummary struct {
	Name      string
	Prefix    string
	CreatedAt time.Time
}

// RuntimeKeyIdentity identifies the authenticated owner of a runtime API key.
type RuntimeKeyIdentity struct {
	ClientID string
	UserID   string
	UserName string
	Role     config.Role
}

// MaxUserAPIKeys returns the configured per-user cap on portal-created API keys.
func (e *Engine) MaxUserAPIKeys() int {
	return e.cfg.Policy.MaxUserAPIKeys
}

// AuthenticateRuntimeKey checks rawKey against the lock-free SHA-256 index of active runtime keys.
func (e *Engine) AuthenticateRuntimeKey(rawKey []byte) (RuntimeKeyIdentity, bool) {
	if !bytes.HasPrefix(rawKey, []byte(apiKeyPrefix)) {
		return RuntimeKeyIdentity{}, false
	}

	idx := e.runtimeKeyIndex.Load()
	if idx == nil || len(*idx) == 0 {
		return RuntimeKeyIdentity{}, false
	}

	digest := sha256.Sum256(rawKey)
	id, ok := (*idx)[digest]
	if !ok {
		return RuntimeKeyIdentity{}, false
	}

	return id, true
}

var runtimeClientIDPattern = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*$`)

func (e *Engine) reconcileRuntimeClients() []string {
	if len(e.state.RuntimeClients) == 0 {
		e.rebuildRuntimeKeyIndexLocked()

		return nil
	}

	ids := make([]string, 0, len(e.state.RuntimeClients))
	for id := range e.state.RuntimeClients {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	var warnings []string
	for _, id := range ids {
		rc := e.state.RuntimeClients[id]
		var reason string
		switch {
		case !runtimeClientIDPattern.MatchString(id):
			reason = "invalid client ID"
		case !hasUser(e.cfg.Users, rc.User):
			reason = fmt.Sprintf("owner user %q no longer exists", rc.User)
		case e.suppressedClientIDs[id]:
			reason = fmt.Sprintf("owner user %q was skipped at startup", rc.User)
		case hasClient(e.cfg.Clients, id):
			reason = "client ID collides with static config"
		case !isValidSHA256Hex(rc.KeySHA256):
			reason = "invalid key_sha256 digest"
		}
		if reason != "" {
			warnings = append(warnings, fmt.Sprintf("ignoring persisted runtime client %q: %s", id, reason))
		}
	}

	e.rebuildRuntimeKeyIndexLocked()

	return warnings
}

func hasUser(users map[string]config.UserConfig, id string) bool {
	_, ok := users[id]

	return ok
}

func hasClient(clients map[string]config.ClientConfig, id string) bool {
	_, ok := clients[id]

	return ok
}

func isValidSHA256Hex(s string) bool {
	b, err := hex.DecodeString(s)

	return err == nil && len(b) == sha256.Size
}

func (e *Engine) rebuildRuntimeKeyIndexLocked() {
	if len(e.state.RuntimeClients) == 0 {
		e.runtimeKeyIndex.Store(nil)

		return
	}

	idx := make(map[[sha256.Size]byte]RuntimeKeyIdentity, len(e.state.RuntimeClients))
	for cid, rc := range e.state.RuntimeClients {
		if !runtimeClientIDPattern.MatchString(cid) || hasClient(e.cfg.Clients, cid) || e.suppressedClientIDs[cid] {
			continue
		}
		u, ok := e.cfg.Users[rc.User]
		if !ok {
			continue
		}
		rawDigest, err := hex.DecodeString(rc.KeySHA256)
		if err != nil || len(rawDigest) != sha256.Size {
			continue
		}
		var digest [sha256.Size]byte
		copy(digest[:], rawDigest)
		idx[digest] = RuntimeKeyIdentity{
			ClientID: cid,
			UserID:   rc.User,
			UserName: u.Name,
			Role:     u.Role,
		}
	}

	e.runtimeKeyIndex.Store(&idx)
}

func (e *Engine) clientLocked(clientID string) (userID string, autoReserve bool, metricsClientID string, ok bool) {
	autoReserve, _ = e.clientAutoReserveLocked(clientID)
	if cl, found := e.cfg.Clients[clientID]; found {
		return cl.User, autoReserve, clientID, true
	}
	if rc, found := e.state.RuntimeClients[clientID]; found && !e.suppressedClientIDs[clientID] {
		return rc.User, autoReserve, PortalMetricsClientLabel, true
	}

	return "", false, "", false
}

// CreateUserAPIKey mints a new runtime-created API key Client owned by userID and persists its
// SHA-256 hash to state.yaml. The plaintext secret is returned once and never stored.
func (e *Engine) CreateUserAPIKey(userID, rawName string) (ClientSummary, string, error) {
	name := strings.TrimSpace(sanitizeReason(rawName))
	if name == "" || utf8.RuneCountInString(name) > maxAPIKeyNameLen {
		return ClientSummary{}, "", ErrInvalidAPIKeyName
	}

	secret, err := generateAPIKeySecret()
	if err != nil {
		return ClientSummary{}, "", fmt.Errorf("generate API key: %w", err)
	}
	digest := sha256.Sum256([]byte(secret))
	prefix := secret[:apiKeyPrefixChars]
	now := e.now().UTC()

	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return ClientSummary{}, "", ErrUnknownUser
	}

	if blocked, _ := e.isUserBlockedLocked(userID, now); blocked {
		return ClientSummary{}, "", ErrCallerPaused
	}

	limit := e.cfg.Policy.MaxUserAPIKeys
	if limit <= 0 {
		return ClientSummary{}, "", ErrAPIKeysDisabled
	}

	if e.state.RuntimeClients == nil {
		e.state.RuntimeClients = make(map[string]RuntimeClient)
	}

	count := 0
	for cid, rc := range e.state.RuntimeClients {
		if rc.User == userID && !e.suppressedClientIDs[cid] {
			count++
		}
	}
	if count >= limit {
		return ClientSummary{}, "", ErrAPIKeyLimitReached
	}

	clientID, err := e.nextRuntimeClientIDLocked(userID)
	if err != nil {
		return ClientSummary{}, "", err
	}

	e.state.RuntimeClients[clientID] = RuntimeClient{
		User:      userID,
		Name:      name,
		Prefix:    prefix,
		KeySHA256: hex.EncodeToString(digest[:]),
		CreatedAt: now,
	}

	if err := e.saveStateLocked(); err != nil {
		delete(e.state.RuntimeClients, clientID)

		return ClientSummary{}, "", err
	}

	e.rebuildRuntimeKeyIndexLocked()

	return ClientSummary{
		ID:          clientID,
		AutoReserve: false,
		Key: &ClientKeySummary{
			Name:      name,
			Prefix:    prefix,
			CreatedAt: now,
		},
	}, secret, nil
}

// RevokeAPIKey deletes a runtime-created API key Client, persists state.yaml, and cancels any
// in-flight requests using that Client. If requiredOwner is non-empty, ownership must match.
func (e *Engine) RevokeAPIKey(clientID, requiredOwner string) error {
	e.mu.Lock()

	rc, ok := e.state.RuntimeClients[clientID]
	if !ok || (requiredOwner != "" && (rc.User != requiredOwner || e.suppressedClientIDs[clientID])) {
		e.mu.Unlock()

		return ErrUnknownAPIKey
	}

	prevAutoReserve := maps.Clone(e.state.ClientAutoReserve)
	delete(e.state.RuntimeClients, clientID)
	delete(e.state.ClientAutoReserve, clientID)
	if err := e.saveStateLocked(); err != nil {
		e.state.RuntimeClients[clientID] = rc
		e.state.ClientAutoReserve = prevAutoReserve
		e.mu.Unlock()

		return err
	}

	e.rebuildRuntimeKeyIndexLocked()

	var cancels []context.CancelFunc
	for _, req := range e.active {
		if req.clientID == clientID && req.cancel != nil {
			cancels = append(cancels, req.cancel)
		}
	}

	e.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	return nil
}

func (e *Engine) nextRuntimeClientIDLocked(userID string) (string, error) {
	var buf [clientIDRandBytes]byte
	for range 16 {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("generate client id: %w", err)
		}
		candidate := fmt.Sprintf("%s_key_%x", userID, buf[:])
		if _, exists := e.cfg.Clients[candidate]; exists {
			continue
		}
		if _, exists := e.state.RuntimeClients[candidate]; exists {
			continue
		}

		return candidate, nil
	}

	return "", errors.New("failed to allocate unique runtime client id")
}

func generateAPIKeySecret() (string, error) {
	var buf [apiKeyRandBytes]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}

	return apiKeyPrefix + base64.RawURLEncoding.EncodeToString(buf[:]), nil
}
