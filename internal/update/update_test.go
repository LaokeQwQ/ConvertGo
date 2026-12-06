package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func testKeys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func signedTestManifest(t *testing.T, priv ed25519.PrivateKey, version string, assets []manifestAsset) []byte {
	t.Helper()
	m := Manifest{Version: version, Assets: assets}
	sig, err := signManifest(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	m.Signature = base64.StdEncoding.EncodeToString(sig)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testManifest(t *testing.T, priv ed25519.PrivateKey, data []byte) []byte {
	t.Helper()
	sum := sha256.Sum256(data)
	return signedTestManifest(t, priv, "v1.2.3", []manifestAsset{
		{OS: runtime.GOOS, Arch: runtime.GOARCH, Filename: "package", SHA256: fmt.Sprintf("%x", sum[:]), Size: int64(len(data))},
	})
}

func testServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(handler)
	t.Cleanup(s.Close)
	return s
}

func sourceForTest(url string, pub ed25519.PublicKey, server *httptest.Server) UpdateSource {
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	return UpdateSource{Kind: SourceMirror, MirrorURL: url, publicKey: pub, rootCAs: pool}
}

func TestCheckAndDownloadValidSignedManifest(t *testing.T) {
	pub, priv := testKeys(t)
	payload := []byte("valid package")
	var mu sync.Mutex
	var userAgents []string
	var server *httptest.Server
	server = testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		userAgents = append(userAgents, r.Header.Get("User-Agent"))
		mu.Unlock()
		switch r.URL.Path {
		case "/update-manifest.json":
			_, _ = w.Write(testManifest(t, priv, payload))
		case "/package":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	source := sourceForTest(server.URL, pub, server)
	release, err := Check(context.Background(), "owner/repo", source)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "download.pkg")
	if err := Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("download = %q, want %q", got, payload)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(userAgents) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(userAgents))
	}
	for i, ua := range userAgents {
		if ua != userAgent {
			t.Errorf("request %d User-Agent = %q, want %q", i, ua, userAgent)
		}
	}
}

func TestCheckRejectsManifestTampering(t *testing.T) {
	pub, priv := testKeys(t)
	server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		b := testManifest(t, priv, []byte("x"))
		b = []byte(strings.Replace(string(b), `"version":"v1.2.3"`, `"version":"v9.9.9"`, 1))
		_, _ = w.Write(b)
	}))
	_, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
	if err == nil {
		t.Fatal("tampered manifest was accepted")
	}
}

func TestDownloadRejectsWrongTarget(t *testing.T) {
	pub, priv := testKeys(t)
	payload := []byte("package")
	var server *httptest.Server
	server = testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/update-manifest.json" {
			_, _ = w.Write(testManifest(t, priv, payload))
			return
		}
		_, _ = w.Write(payload)
	}))
	release, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "download.pkg")
	if err := Download(context.Background(), release, RuntimeTarget{OS: "other", Arch: runtime.GOARCH}, dst); err == nil {
		t.Fatal("wrong target was accepted")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("destination exists after rejection: %v", err)
	}
}

func TestCheckRejectsDisallowedRedirect(t *testing.T) {
	pub, _ := testKeys(t)
	outside := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", outside.URL)
		w.WriteHeader(http.StatusFound)
	}))
	_, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
	if err == nil {
		t.Fatal("disallowed redirect was followed")
	}
}

func TestCheckResolvesSiblingURLAfterRedirect(t *testing.T) {
	pub, priv := testKeys(t)
	payload := []byte("redirected-release-binary")
	server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest/update-manifest.json":
			http.Redirect(w, r, "/releases/v1.2.3/update-manifest.json", http.StatusFound)
		case "/releases/v1.2.3/update-manifest.json":
			_, _ = w.Write(testManifest(t, priv, payload))
		case "/releases/v1.2.3/package":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	source := sourceForTest(server.URL+"/latest", pub, server)
	release, err := Check(context.Background(), "owner/repo", source)
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	wantURL := server.URL + "/releases/v1.2.3/package"
	if len(release.Assets) != 1 || release.Assets[0].URL != wantURL {
		t.Fatalf("asset URL = %v, want %q", release.Assets, wantURL)
	}
	dst := filepath.Join(t.TempDir(), "package")
	if err := Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst); err != nil {
		t.Fatalf("Download after redirect failed: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("downloaded=%q err=%v", got, err)
	}
}

func TestSameOriginNormalizesDefaultPort443(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://mirror.example/a", "https://mirror.example:443/b", true},
		{"https://MIRROR.EXAMPLE:443/a", "https://mirror.example/b", true},
		{"https://[::1]:443/a", "https://[::1]/b", true},
		{"https://mirror.example:8443/a", "https://mirror.example/b", false},
		{"https://mirror.example:8443/a", "https://mirror.example:8443/b", true},
		{"https://mirror.example/a", "https://other.example/b", false},
	}
	for _, tc := range cases {
		ua, err := url.Parse(tc.a)
		if err != nil {
			t.Fatal(err)
		}
		ub, err := url.Parse(tc.b)
		if err != nil {
			t.Fatal(err)
		}
		if got := sameOrigin(ua, ub); got != tc.want {
			t.Errorf("sameOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckRejectsDuplicateTargetsAndDotFilenames(t *testing.T) {
	pub, priv := testKeys(t)
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("x")))

	t.Run("duplicate targets", func(t *testing.T) {
		body := signedTestManifest(t, priv, "v1.2.3", []manifestAsset{
			{OS: runtime.GOOS, Arch: runtime.GOARCH, Filename: "pkg-a", SHA256: sum, Size: 1},
			{OS: runtime.GOOS, Arch: runtime.GOARCH, Filename: "pkg-b", SHA256: sum, Size: 1},
		})
		server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		}))
		if _, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server)); err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("expected duplicate target error, got %v", err)
		}
	})

	for _, badName := range []string{".", ".."} {
		t.Run("filename_"+badName, func(t *testing.T) {
			body := signedTestManifest(t, priv, "v1.2.3", []manifestAsset{
				{OS: runtime.GOOS, Arch: runtime.GOARCH, Filename: badName, SHA256: sum, Size: 1},
			})
			server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(body)
			}))
			if _, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server)); err == nil {
				t.Fatalf("manifest with filename %q was accepted", badName)
			}
			if _, err := siblingAssetURL("https://mirror.example/update-manifest.json", badName); err == nil {
				t.Fatalf("siblingAssetURL accepted %q", badName)
			}
		})
	}
}

func TestHTTPClientTimeoutSplitAndProxy(t *testing.T) {
	source := UpdateSource{Kind: SourceGitHub}
	checkClient, err := newHTTPClient(source)
	if err != nil {
		t.Fatal(err)
	}
	if checkClient.Timeout != checkTimeout {
		t.Fatalf("checkClient.Timeout = %s, want %s", checkClient.Timeout, checkTimeout)
	}
	dlClient, err := newDownloadHTTPClient(source)
	if err != nil {
		t.Fatal(err)
	}
	if dlClient.Timeout != 0 {
		t.Fatalf("dlClient.Timeout = %s, want 0 (unbounded total duration)", dlClient.Timeout)
	}
	tr, ok := dlClient.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("expected download transport to respect environment proxy, got %#v", dlClient.Transport)
	}
}

func TestDownloadStallTimeoutAndSlowProgress(t *testing.T) {
	origStall := downloadStallTimeout
	downloadStallTimeout = 150 * time.Millisecond
	t.Cleanup(func() { downloadStallTimeout = origStall })

	t.Run("steady slow download exceeding stall window succeeds", func(t *testing.T) {
		pub, priv := testKeys(t)
		chunks := [][]byte{[]byte("chunk1-"), []byte("chunk2-"), []byte("chunk3-"), []byte("chunk4-"), []byte("chunk5")}
		var payload []byte
		for _, c := range chunks {
			payload = append(payload, c...)
		}
		server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/update-manifest.json" {
				_, _ = w.Write(testManifest(t, priv, payload))
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			flusher, _ := w.(http.Flusher)
			for i, c := range chunks {
				if i > 0 {
					time.Sleep(55 * time.Millisecond)
				}
				_, _ = w.Write(c)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		release, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(t.TempDir(), "slow.pkg")
		if err := Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst); err != nil {
			t.Fatalf("steady slow download failed: %v", err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || string(got) != string(payload) {
			t.Fatalf("got=%q err=%v", got, err)
		}
	})

	t.Run("stalled download times out and cleans temp file", func(t *testing.T) {
		pub, priv := testKeys(t)
		payload := []byte("0123456789abcdef")
		releaseConn := make(chan struct{})
		t.Cleanup(func() { close(releaseConn) })
		server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/update-manifest.json" {
				_, _ = w.Write(testManifest(t, priv, payload))
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			_, _ = w.Write(payload[:4])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-releaseConn:
			}
		}))
		release, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		dst := filepath.Join(dir, "stalled.pkg")
		err = Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected stall DeadlineExceeded error, got %v", err)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("temporary or partial file leaked after stall: %v err=%v", entries, readErr)
		}
	})

	t.Run("caller cancellation returns context.Canceled", func(t *testing.T) {
		pub, priv := testKeys(t)
		payload := []byte("0123456789abcdef")
		started := make(chan struct{})
		releaseConn := make(chan struct{})
		t.Cleanup(func() { close(releaseConn) })
		server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/update-manifest.json" {
				_, _ = w.Write(testManifest(t, priv, payload))
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			_, _ = w.Write(payload[:2])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			close(started)
			select {
			case <-r.Context().Done():
			case <-releaseConn:
			}
		}))
		release, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()
		dst := filepath.Join(t.TempDir(), "cancelled.pkg")
		err = Download(ctx, release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestDownloadReplacesExistingFileAndPreservesOnHashMismatch(t *testing.T) {
	pub, priv := testKeys(t)
	payload := []byte("verified-new-installer")
	corrupt := false
	server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/update-manifest.json" {
			_, _ = w.Write(testManifest(t, priv, payload))
			return
		}
		if corrupt {
			_, _ = w.Write([]byte("tampered-new-installer"))
			return
		}
		_, _ = w.Write(payload)
	}))
	release, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "installer.bin")
	if err := os.WriteFile(dst, []byte("existing-old-installer"), 0o600); err != nil {
		t.Fatal(err)
	}

	corrupt = true
	if err := Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst); err == nil {
		t.Fatal("corrupt payload accepted")
	}
	kept, err := os.ReadFile(dst)
	if err != nil || string(kept) != "existing-old-installer" {
		t.Fatalf("failed download modified existing destination: %q err=%v", kept, err)
	}

	corrupt = false
	if err := Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, dst); err != nil {
		t.Fatalf("overwrite existing destination failed: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("destination = %q, want %q (err=%v)", got, payload, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "installer.bin" {
		t.Fatalf("unexpected files left in destination dir: %v err=%v", entries, err)
	}
}

func TestMirrorSourceAllowsOnlyItsOriginAndGitHubReleaseHosts(t *testing.T) {
	source := UpdateSource{Kind: SourceMirror, MirrorURL: "https://mirror.example"}
	client, err := newHTTPClient(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"https://mirror.example/package", "https://mirror.example:443/package", "https://github.com/owner/repo/releases/download/v1.2.3/app.zip", "https://release-assets.githubusercontent.com/package"} {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.CheckRedirect(req, nil); err != nil {
			t.Errorf("approved update host %q rejected: %v", raw, err)
		}
		asset := Asset{OS: "darwin", Arch: "arm64", Filename: "app.zip", URL: raw, SHA256: strings.Repeat("0", 64), Size: 1}
		if err := validateAsset(asset, source); err != nil {
			t.Errorf("approved asset host %q rejected: %v", raw, err)
		}
	}
	req, err := http.NewRequest(http.MethodGet, "https://attacker.example/package", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CheckRedirect(req, nil); err == nil {
		t.Fatal("redirect to an unrelated origin was accepted")
	}
	asset := Asset{OS: "darwin", Arch: "arm64", Filename: "app.zip", URL: req.URL.String(), SHA256: strings.Repeat("0", 64), Size: 1}
	if err := validateAsset(asset, source); err == nil {
		t.Fatal("asset on an unrelated origin was accepted")
	}
}

func TestManifestRejectsPathUnsafeVersion(t *testing.T) {
	encoded, err := json.Marshal(Manifest{Version: "../v1.2.3", Assets: []manifestAsset{{Filename: "app.zip"}}, Signature: "signature"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeManifest(encoded); err == nil {
		t.Fatal("path-unsafe version was accepted")
	}
}

func TestCheckAndDownloadEnforceSizeLimits(t *testing.T) {
	pub, priv := testKeys(t)
	payload := []byte("package")
	var server *httptest.Server
	server = testServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/update-manifest.json" {
			_, _ = w.Write(testManifest(t, priv, payload))
			return
		}
		_, _ = w.Write(payload)
	}))
	release, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server))
	if err != nil {
		t.Fatal(err)
	}
	release.Assets[0].Size = maxAssetSize + 1
	manifest := Manifest{Version: release.Version, Assets: []manifestAsset{signedAsset(release.Assets[0])}}
	sig, err := signManifest(manifest, priv)
	if err != nil {
		t.Fatal(err)
	}
	release.Signature = base64.StdEncoding.EncodeToString(sig)
	if err := Download(context.Background(), release, RuntimeTarget{OS: runtime.GOOS, Arch: runtime.GOARCH}, filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("oversize asset metadata was accepted")
	}
}

func TestEmptyMirrorResetsToGitHubSource(t *testing.T) {
	source := UpdateSource{Kind: SourceMirror, MirrorURL: "https://mirror.example"}
	source.Reset()
	if source.MirrorURL != "" {
		t.Fatalf("mirror remains configured: %q", source.MirrorURL)
	}
	if !source.usesGitHub() {
		t.Fatal("empty mirror did not select canonical GitHub")
	}
}

func TestCheckRejectsOversizedManifest(t *testing.T) {
	pub, _ := testKeys(t)
	server := testServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, maxManifestSize+1))
	}))
	if _, err := Check(context.Background(), "owner/repo", sourceForTest(server.URL, pub, server)); err == nil {
		t.Fatal("oversized manifest was accepted")
	}
}

func TestManifestSignatureEncodingIsDeterministic(t *testing.T) {
	pub, priv := testKeys(t)
	m := Manifest{Version: "v1.0.0", Assets: []manifestAsset{{OS: "z", Arch: "a", Filename: "z", SHA256: strings.Repeat("0", 64), Size: 1}, {OS: "a", Arch: "z", Filename: "a", SHA256: strings.Repeat("1", 64), Size: 1}}}
	sig, err := signManifest(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	m.Signature = base64.StdEncoding.EncodeToString(sig)
	encoded, err := marshalManifest(m, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyManifest(m, pub); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "signature") {
		t.Fatal("signature included in signed encoding")
	}
	if strings.Contains(string(encoded), `"url"`) {
		t.Fatal("asset download URL must not be included in the signed manifest")
	}
	if strings.HasSuffix(string(encoded), "\n") {
		t.Fatal("canonical signed payload has a trailing newline")
	}
	if strings.Index(string(encoded), `"os":"a"`) > strings.Index(string(encoded), `"os":"z"`) {
		t.Fatal("assets were not sorted before signing")
	}
}

func TestManifestRejectsAssetURLField(t *testing.T) {
	data := []byte(`{"version":"v1.2.3","assets":[{"os":"linux","arch":"amd64","filename":"package.tar.gz","url":"https://github.com/owner/repo/package.tar.gz","sha256":"` + strings.Repeat("0", 64) + `","size":1}],"signature":"signature"}`)
	if _, err := decodeManifest(data); err == nil {
		t.Fatal("manifest containing an unapproved asset URL field was accepted")
	}
}
