package utils

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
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

	reader := &VaultReader{
		tokenFile:         strings.TrimSpace(opts.TokenFile),
		timeout:           timeout,
		allowedVaultPaths: normalizeAllowedPaths(opts.AllowedVaultPaths),
	}

	httpClient := config.HttpClient
	if httpClient == nil {
		httpClient = &http.Client{}
	} else {
		cloned := *httpClient
		httpClient = &cloned
	}
	httpClient.Timeout = timeout
	httpClient.CheckRedirect = redirectChecker(reader)
	config.HttpClient = httpClient

	client, err := vault.NewClient(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create Vault client: %w", err)
	}
	reader.client = client

	if strings.TrimSpace(opts.Token) != "" {
		client.SetToken(strings.TrimSpace(opts.Token))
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

// normalizeVaultPath rejects traversal, encoded separators, duplicate slashes
// and other forms that could be normalized differently by Vault or net/http.
func normalizeVaultPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("vault path cannot be empty")
	}
	if strings.TrimSpace(raw) != raw {
		return "", errors.New("vault path must not contain surrounding whitespace")
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return "", errors.New("vault path must not start or end with a slash")
	}
	if strings.ContainsAny(raw, "\\?#%\x00\r\n\t ") {
		return "", errors.New("vault path contains invalid characters")
	}
	if path.Clean(raw) != raw {
		return "", errors.New("vault path must be normalized")
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", errors.New("vault path contains an invalid segment")
		}
	}
	return raw, nil
}

func normalizeAllowedPaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, candidate := range paths {
		candidate = strings.TrimSpace(candidate)
		candidate = strings.TrimSpace(strings.TrimSuffix(candidate, "/"))
		candidate, err := normalizeVaultPath(candidate)
		if err != nil {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		out = append(out, candidate)
	}
	if len(out) == 0 {
		return []string{DefaultVaultPath}
	}
	return out
}

func (r *VaultReader) pathAllowed(vaultPath string) bool {
	normalized, err := normalizeVaultPath(vaultPath)
	if err != nil {
		return false
	}
	for _, allowed := range r.allowedVaultPaths {
		if normalized == allowed || strings.HasPrefix(normalized, allowed+"/") {
			return true
		}
	}
	return false
}

// redirectChecker prevents Vault (or a proxy) from redirecting outside the
// configured path allowlist or to a different host.
func redirectChecker(reader *VaultReader) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after too many Vault redirects")
		}
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return errors.New("vault redirect changed host")
		}
		if !strings.HasPrefix(req.URL.Path, "/v1/") {
			return fmt.Errorf("vault redirect outside v1 API: %s", req.URL.Path)
		}
		relative := strings.TrimPrefix(req.URL.Path, "/v1/")
		normalized, err := normalizeVaultPath(relative)
		if err != nil {
			return fmt.Errorf("vault redirect path rejected: %w", err)
		}
		if !reader.pathAllowed(normalized) {
			return fmt.Errorf("%w: redirect to %s", ErrPathNotAllowed, normalized)
		}
		return nil
	}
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
func (r *VaultReader) ReadDomain(ctx context.Context, vaultPath, key string) (string, error) {
	normalized, err := normalizeVaultPath(vaultPath)
	if err != nil {
		return "", fmt.Errorf("invalid vault path: %w", err)
	}
	if key == "" {
		return "", errors.New("domain key cannot be empty")
	}
	if !r.pathAllowed(normalized) {
		return "", fmt.Errorf("%w: %s", ErrPathNotAllowed, normalized)
	}
	if r.tokenFile != "" {
		if err := r.reloadToken(); err != nil {
			return "", err
		}
	}

	requestCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	secret, err := r.client.Logical().ReadWithContext(requestCtx, normalized)
	if err != nil {
		return "", fmt.Errorf("failed to read secret from Vault at path %s: %w", normalized, err)
	}
	if secret == nil {
		return "", fmt.Errorf("no secret found at Vault path %s", normalized)
	}
	if secret.Data == nil {
		return "", fmt.Errorf("secret at path %s has no data", normalized)
	}

	// For KV v2, data is nested under the "data" key.
	dataRaw, ok := secret.Data["data"]
	if !ok {
		return "", fmt.Errorf("secret at path %s is missing 'data' field (ensure you're using KV v2 path format)", normalized)
	}
	data, ok := dataRaw.(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("secret data at path %s is not a map", normalized)
	}
	valRaw, ok := data[key]
	if !ok {
		return "", fmt.Errorf("domain key '%s' not found in secret at path %s", key, normalized)
	}
	val, ok := valRaw.(string)
	if !ok {
		return "", fmt.Errorf("domain key '%s' at path %s is not a string (got type %T)", key, normalized, valRaw)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("domain key '%s' at path %s is empty", key, normalized)
	}
	return val, nil
}
