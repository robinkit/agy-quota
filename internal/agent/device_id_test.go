package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/config"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/server"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func TestComputeDeviceIDCrossLanguageVectors(t *testing.T) {
	cases := []struct {
		name     string
		hostname string
		osName   string
		arch     string
		homeDir  string
		want     string
	}{
		{
			name:     "windows go style",
			hostname: "MY-PC",
			osName:   "windows",
			arch:     "amd64",
			homeDir:  `C:\Users\Alice`,
			want:     "e658b4d8bb58e0cf",
		},
		{
			name:     "windows node style with trailing slash",
			hostname: "  my-pc  ",
			osName:   "win32",
			arch:     "x64",
			homeDir:  "c:/users/alice/",
			want:     "e658b4d8bb58e0cf",
		},
		{
			name:     "macos darwin arm64 with trailing slash",
			hostname: "MacBook-Pro.local",
			osName:   "darwin",
			arch:     "arm64",
			homeDir:  "/Users/Bob/",
			want:     "6f92918c1cf9ee23",
		},
		{
			name:     "macos darwin arm64 normalized",
			hostname: "macbook-pro.local",
			osName:   "darwin",
			arch:     "arm64",
			homeDir:  "/users/bob",
			want:     "6f92918c1cf9ee23",
		},
		{
			name:     "linux 386 go style",
			hostname: "DEV-BOX",
			osName:   "linux",
			arch:     "386",
			homeDir:  "/home/dev",
			want:     "53b8ab06f63f58e9",
		},
		{
			name:     "linux ia32 node style",
			hostname: "dev-box",
			osName:   "linux",
			arch:     "ia32",
			homeDir:  "/home/dev/",
			want:     "53b8ab06f63f58e9",
		},
	}

	hex16 := regexp.MustCompile(`^[a-f0-9]{16}$`)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeDeviceIDFromParts(tc.hostname, tc.osName, tc.arch, tc.homeDir)
			if !hex16.MatchString(got) {
				t.Fatalf("device_id %q does not match 16-char lowercase hex", got)
			}
			if got != tc.want {
				t.Fatalf("ComputeDeviceIDFromParts(%q,%q,%q,%q) = %q, want %q",
					tc.hostname, tc.osName, tc.arch, tc.homeDir, got, tc.want)
			}
		})
	}

	localID := ComputeDeviceID()
	if !hex16.MatchString(localID) {
		t.Fatalf("ComputeDeviceID() returned invalid hex16: %q", localID)
	}
}

func TestAgentSendsDeviceIDOnJoinAndIngest(t *testing.T) {
	srvStore, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()
	boot, err := srvStore.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(srvStore)

	var mu sync.Mutex
	var joinDeviceIDs []string
	var ingestDeviceIDs []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		if r.URL.Path == "/api/carpool/join" {
			if s, ok := body["device_id"].(string); ok {
				joinDeviceIDs = append(joinDeviceIDs, s)
			}
		} else if r.URL.Path == "/api/ingest" {
			if s, ok := body["device_id"].(string); ok {
				ingestDeviceIDs = append(ingestDeviceIDs, s)
			}
		}
		mu.Unlock()
		srv.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	baseDir := t.TempDir()
	appStorage := filepath.Join(baseDir, "app_storage.json")
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"alice@gmail.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	cfg := &config.AgentConfig{
		ServerURL:   proxy.URL,
		CarpoolCode: boot.DefaultCarpoolCode,
		Email:       "alice@gmail.com",
	}
	cfg.Normalize()

	expectedDevID := "e658b4d8bb58e0cf"
	ag := New(cfg, agentStore, Options{
		StatePath:      filepath.Join(t.TempDir(), "state.json"),
		AppStoragePath: appStorage,
		Logger:         log.New(io.Discard, "", 0),
		DefaultRoots:   []scanner.SourceRoot{},
		DeviceID:       expectedDevID,
		NowFunc:        func() time.Time { return time.Now().UTC() },
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			return nil, scanner.ErrAgyNotFound
		},
	})

	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(joinDeviceIDs) != 1 || joinDeviceIDs[0] != expectedDevID {
		t.Fatalf("expected join device_id=%q, got %v", expectedDevID, joinDeviceIDs)
	}
	if len(ingestDeviceIDs) != 1 || ingestDeviceIDs[0] != expectedDevID {
		t.Fatalf("expected ingest device_id=%q, got %v", expectedDevID, ingestDeviceIDs)
	}
}
