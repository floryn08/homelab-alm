package utils

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testProdDomainKey = "prodDomain"
	testToken         = "test-token"
)

type fakeVault struct {
	mu          sync.Mutex
	lastToken   string
	requestPath string
	status      int
	body        string
	delay       time.Duration
	calls       int
}

func (f *fakeVault) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls++
	f.lastToken = r.Header.Get("X-Vault-Token")
	f.requestPath = r.URL.Path
	status, body, delay := f.status, f.body, f.delay
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	if body == "" {
		body = `{"data":{"data":{"prodDomain":"example.com"},"metadata":{"version":1}}}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func newFakeReader(t *testing.T, fake *fakeVault, opts VaultOptions) *VaultReader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	if opts.Address == "" {
		opts.Address = server.URL
	}
	if opts.Token == "" {
		opts.Token = testToken
	}
	if opts.Timeout == 0 {
		opts.Timeout = time.Second
	}
	if len(opts.AllowedVaultPaths) == 0 {
		opts.AllowedVaultPaths = []string{DefaultVaultPath}
	}
	reader, err := NewVaultReader(opts)
	if err != nil {
		t.Fatalf("NewVaultReader: %v", err)
	}
	return reader
}

func TestReadDomainSuccess(t *testing.T) {
	fake := &fakeVault{}
	reader := newFakeReader(t, fake, VaultOptions{})

	value, err := reader.ReadDomain(context.Background(), DefaultVaultPath, testProdDomainKey)
	if err != nil {
		t.Fatalf("ReadDomain returned error: %v", err)
	}
	if value != "example.com" {
		t.Fatalf("value = %q, want example.com", value)
	}
	if fake.requestPath != "/v1/kv/data/domains" {
		t.Errorf("request path = %q", fake.requestPath)
	}
	if fake.lastToken != testToken {
		t.Errorf("token header = %q", fake.lastToken)
	}
}

func TestReadDomainValidation(t *testing.T) {
	fake := &fakeVault{}
	reader := newFakeReader(t, fake, VaultOptions{})

	tests := []struct {
		name string
		path string
		key  string
		want error
	}{
		{name: "empty path", path: "", key: testProdDomainKey},
		{name: "empty key", path: DefaultVaultPath, key: ""},
		{name: "disallowed path", path: "kv/data/secrets", key: testProdDomainKey, want: ErrPathNotAllowed},
		{name: "dot-segment traversal", path: DefaultVaultPath + "/../secret/data/foo", key: testProdDomainKey},
		{name: "deep traversal", path: DefaultVaultPath + "/../../../secret/data/foo", key: testProdDomainKey},
		{name: "encoded traversal", path: DefaultVaultPath + "/%2e%2e/secret/data/foo", key: testProdDomainKey},
		{name: "double slash", path: DefaultVaultPath + "//extra", key: testProdDomainKey},
		{name: "dot segment", path: DefaultVaultPath + "/./extra", key: testProdDomainKey},
		{name: "leading slash", path: "/" + DefaultVaultPath, key: testProdDomainKey},
		{name: "trailing slash", path: DefaultVaultPath + "/", key: testProdDomainKey},
		{name: "backslash", path: DefaultVaultPath + "\\..\\secret", key: testProdDomainKey},
		{name: "query string", path: DefaultVaultPath + "?foo=bar", key: testProdDomainKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := reader.ReadDomain(context.Background(), tt.path, tt.key)
			if err == nil {
				t.Fatal("expected error")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
	if fake.calls != 0 {
		t.Fatalf("Vault was called %d times for invalid/disallowed paths", fake.calls)
	}
}

func TestReadDomainRejectsUnsafePathsWithoutCallingVault(t *testing.T) {
	unsafePaths := []string{
		DefaultVaultPath + "/../secret/data/foo",
		DefaultVaultPath + "/../../../secret/data/foo",
		DefaultVaultPath + "/%2e%2e/secret/data/foo",
		DefaultVaultPath + "//extra",
		DefaultVaultPath + "/./extra",
		"/" + DefaultVaultPath,
		DefaultVaultPath + "/",
		DefaultVaultPath + "\\..\\secret",
		DefaultVaultPath + "?foo=bar",
	}
	for _, path := range unsafePaths {
		t.Run(path, func(t *testing.T) {
			fake := &fakeVault{}
			reader := newFakeReader(t, fake, VaultOptions{})
			if _, err := reader.ReadDomain(context.Background(), path, testProdDomainKey); err == nil {
				t.Fatal("expected unsafe path to be rejected")
			}
			if fake.calls != 0 {
				t.Fatalf("Vault was called %d times for unsafe path %q", fake.calls, path)
			}
		})
	}
}

func TestReadDomainRejectsOffAllowlistRedirect(t *testing.T) {
	var outsideCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/" + DefaultVaultPath:
			http.Redirect(w, r, "/v1/secret/data/outside", http.StatusTemporaryRedirect)
		case "/v1/secret/data/outside":
			outsideCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"data":{"prodDomain":"outside.example"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	reader, err := NewVaultReader(VaultOptions{
		Address:           server.URL,
		Token:             testToken,
		Timeout:           time.Second,
		AllowedVaultPaths: []string{DefaultVaultPath},
	})
	if err != nil {
		t.Fatalf("NewVaultReader: %v", err)
	}
	if _, err := reader.ReadDomain(context.Background(), DefaultVaultPath, testProdDomainKey); err == nil {
		t.Fatal("expected redirect outside allowlist to be rejected")
	}
	if outsideCalls != 0 {
		t.Fatalf("off-allowlist redirect target was requested %d times", outsideCalls)
	}
}

func TestNormalizeVaultPath(t *testing.T) {
	if got, err := normalizeVaultPath("kv/data/domains"); err != nil || got != DefaultVaultPath {
		t.Fatalf("normalizeVaultPath(valid) = %q, %v", got, err)
	}
	for _, path := range []string{"", " kv/data/domains", "kv/data/domains/", "/kv/data/domains", "kv//data/domains", "kv/data/./domains", "kv/data/../domains", "kv/data/%2e%2e/x", `kv\data`} {
		if _, err := normalizeVaultPath(path); err == nil {
			t.Errorf("normalizeVaultPath(%q) returned nil error", path)
		}
	}
}

func TestReadDomainParsingErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		key  string
	}{
		{name: "missing data field", body: `{"data":{"other":"x"}}`, key: testProdDomainKey},
		{name: "non-map data", body: `{"data":{"data":"nope"}}`, key: testProdDomainKey},
		{name: "missing key", body: `{"data":{"data":{"other":"x"}}}`, key: testProdDomainKey},
		{name: "non-string value", body: `{"data":{"data":{"prodDomain":123}}}`, key: testProdDomainKey},
		{name: "empty value", body: `{"data":{"data":{"prodDomain":"  "}}}`, key: testProdDomainKey},
		{name: "null secret", body: `{"data":null}`, key: testProdDomainKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeVault{body: tt.body}
			reader := newFakeReader(t, fake, VaultOptions{})
			if _, err := reader.ReadDomain(context.Background(), DefaultVaultPath, tt.key); err == nil {
				t.Fatal("expected parsing error, got nil")
			}
		})
	}
}

func TestReadDomainContextTimeout(t *testing.T) {
	fake := &fakeVault{delay: 500 * time.Millisecond}
	reader := newFakeReader(t, fake, VaultOptions{Timeout: 50 * time.Millisecond})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := reader.ReadDomain(ctx, DefaultVaultPath, testProdDomainKey)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("ReadDomain took %v, expected timeout near 50ms", elapsed)
	}
}

func TestReadDomainTokenFileReload(t *testing.T) {
	fake := &fakeVault{}
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	reader, err := NewVaultReader(VaultOptions{
		Address:           server.URL,
		TokenFile:         tokenPath,
		Timeout:           time.Second,
		AllowedVaultPaths: []string{DefaultVaultPath},
	})
	if err != nil {
		t.Fatalf("NewVaultReader: %v", err)
	}
	if _, err := reader.ReadDomain(context.Background(), DefaultVaultPath, testProdDomainKey); err != nil {
		t.Fatal(err)
	}
	if fake.lastToken != "first-token" {
		t.Fatalf("first token = %q", fake.lastToken)
	}
	if err := os.WriteFile(tokenPath, []byte("second-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadDomain(context.Background(), DefaultVaultPath, testProdDomainKey); err != nil {
		t.Fatal(err)
	}
	if fake.lastToken != "second-token" {
		t.Fatalf("second token = %q", fake.lastToken)
	}
}

func TestReadDomainHTTPError(t *testing.T) {
	body := `{"errors":["permission denied"]}`
	fake := &fakeVault{status: http.StatusForbidden, body: body}
	reader := newFakeReader(t, fake, VaultOptions{})
	_, err := reader.ReadDomain(context.Background(), DefaultVaultPath, testProdDomainKey)
	if err == nil {
		t.Fatal("expected HTTP error")
	}
	if !strings.Contains(err.Error(), "failed to read secret") {
		t.Fatalf("error = %v", err)
	}
}

func TestNormalizeAllowedPaths(t *testing.T) {
	got := normalizeAllowedPaths([]string{" kv/data/domains/ ", DefaultVaultPath, ""})
	if len(got) != 1 || got[0] != DefaultVaultPath {
		t.Fatalf("normalizeAllowedPaths = %#v", got)
	}
	if got := normalizeAllowedPaths(nil); len(got) != 1 || got[0] != DefaultVaultPath {
		t.Fatalf("default allowed paths = %#v", got)
	}
}

func TestPathAllowedPrefixBoundary(t *testing.T) {
	reader := &VaultReader{allowedVaultPaths: normalizeAllowedPaths([]string{DefaultVaultPath})}
	if !reader.pathAllowed(DefaultVaultPath) || !reader.pathAllowed(DefaultVaultPath+"/extra") {
		t.Error("expected allowed path and subpath")
	}
	if reader.pathAllowed("kv/data/domains-evil") {
		t.Error("prefix without path boundary must not be allowed")
	}
}

func ExampleVaultReader() {
	reader, err := NewVaultReader(VaultOptions{Timeout: time.Second, AllowedVaultPaths: []string{DefaultVaultPath}})
	if err != nil {
		fmt.Println(err)
		return
	}
	_ = reader
	fmt.Println(DefaultVaultPath)
	// Output: kv/data/domains
}
