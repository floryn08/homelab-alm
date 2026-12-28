package utils

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	vault "github.com/hashicorp/vault/api"
)

const (
	// DefaultVaultPath is the default KV v2 path for domain configuration.
	DefaultVaultPath = "kv/data/domains"
	// DefaultRequestTimeout bounds a single Vault request.
	DefaultRequestTimeout = 15 * time.Second
)

// ErrPathNotAllowed is returned when a request uses a Vault path outside the
// configured allowlist.
var ErrPathNotAllowed = errors.New("vault path is not allowed")

// DomainReader resolves a domain key from a Vault KV v2 path.
type DomainReader interface {
	ReadDomain(ctx context.Context, path, key string) (string, error)
}

// VaultOptions configures a VaultReader. Address and Token are primarily for
// tests; production uses VAULT_ADDR and VAULT_TOKEN from the environment.
type VaultOptions struct {
	Address           string
	Token             string
	TokenFile         string
	Timeout           time.Duration
	AllowedVaultPaths []string
}

// VaultReader reads domain values from Vault KV v2 with a context timeout and
// an explicit path allowlist.
type VaultReader struct {
	client            *vault.Client
	tokenFile         string
	timeout           time.Duration
	allowedVaultPaths []string
}

// NewVaultReader creates a Vault client from the environment (or the supplied
// test options) and returns a reader.
func NewVaultReader(opts VaultOptions) (*VaultReader, error) {
	config := vault.DefaultConfig()
	if config == nil {
		return nil, errors.New("failed to create Vault config")
	}
	if config.Error != nil {
		return nil, fmt.Errorf("failed to create Vault config: %w", config.Error)
	}
	if strings.TrimSpace(opts.Address) != "" {
		config.Address = strings.TrimSpace(opts.Address)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	config.Timeout = timeout

	client, err := vault.NewClient(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create Vault client: %w", err)
	}
	if strings.TrimSpace(opts.Token) != "" {
		client.SetToken(strings.TrimSpace(opts.Token))
	}

	allowed := normalizeAllowedPaths(opts.AllowedVaultPaths)
	reader := &VaultReader{
		client:            client,
		tokenFile:         strings.TrimSpace(opts.TokenFile),
		timeout:           timeout,
		allowedVaultPaths: allowed,
	}
	if reader.tokenFile == "" {
		reader.tokenFile = strings.TrimSpace(os.Getenv("VAULT_TOKEN_FILE"))
	}
	if reader.tokenFile != "" {
		if err := reader.reloadToken(); err != nil {
			return nil, err
		}
	}
	return reader, nil
}

func normalizeAllowedPaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		path = strings.TrimSpace(strings.TrimSuffix(path, "/"))
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		out = append(out, path)
	}
	if len(out) == 0 {
		return []string{DefaultVaultPath}
	}
	return out
}

func (r *VaultReader) pathAllowed(path string) bool {
	path = strings.TrimSpace(strings.TrimSuffix(path, "/"))
	for _, allowed := range r.allowedVaultPaths {
		if path == allowed || strings.HasPrefix(path, allowed+"/") {
			return true
		}
	}
	return false
}

func (r *VaultReader) reloadToken() error {
	data, err := os.ReadFile(r.tokenFile)
	if err != nil {
		return fmt.Errorf("failed to read Vault token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return errors.New("vault token file is empty")
	}
	r.client.SetToken(token)
	return nil
}

// ReadDomain reads a key from a Vault KV v2 path. The error messages include
// the path/key but never the secret value.
func (r *VaultReader) ReadDomain(ctx context.Context, path, key string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("vault path cannot be empty")
	}
	if key == "" {
		return "", fmt.Errorf("domain key cannot be empty")
	}
	if !r.pathAllowed(path) {
		return "", fmt.Errorf("%w: %s", ErrPathNotAllowed, path)
	}
	if r.tokenFile != "" {
		if err := r.reloadToken(); err != nil {
			return "", err
		}
	}

	requestCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	secret, err := r.client.Logical().ReadWithContext(requestCtx, path)
	if err != nil {
		return "", fmt.Errorf("failed to read secret from Vault at path %s: %w", path, err)
	}
	if secret == nil {
		return "", fmt.Errorf("no secret found at Vault path %s", path)
	}
	if secret.Data == nil {
		return "", fmt.Errorf("secret at path %s has no data", path)
	}

	// For KV v2, data is nested under the "data" key.
	dataRaw, ok := secret.Data["data"]
	if !ok {
		return "", fmt.Errorf("secret at path %s is missing 'data' field (ensure you're using KV v2 path format)", path)
	}
	data, ok := dataRaw.(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("secret data at path %s is not a map", path)
	}
	valRaw, ok := data[key]
	if !ok {
		return "", fmt.Errorf("domain key '%s' not found in secret at path %s", key, path)
	}
	val, ok := valRaw.(string)
	if !ok {
		return "", fmt.Errorf("domain key '%s' at path %s is not a string (got type %T)", key, path, valRaw)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("domain key '%s' at path %s is empty", key, path)
	}
	return val, nil
}
