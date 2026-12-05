//go:build !demo

package device

import (
	mrand "math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/uc"
	"github.com/google/uuid"
)

func TestNewDeviceNameUsesSimulatedProfile(t *testing.T) {
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureDevice(cfg, ""); err != nil {
		t.Fatal(err)
	}
	modelName := modelNameFromID(cfg.Device.Model)
	username, found := strings.CutPrefix(cfg.Device.DeviceName, modelName+" ")
	if !found {
		t.Fatal("simulated nickname does not match the saved model")
	}
	known := false
	for _, name := range append(append([]string{}, cnUsernames...), enUsernames...) {
		known = known || name == username
	}
	if !known {
		t.Fatal("default nickname did not use a simulated username")
	}
	want := cfg.Device
	if err := EnsureDevice(cfg, ""); err != nil || cfg.Device != want {
		t.Fatal("simulated nickname changed on restart")
	}
	first := GenerateDeviceName("Mac mini", mrand.New(mrand.NewSource(17)))
	second := GenerateDeviceName("Mac mini", mrand.New(mrand.NewSource(17)))
	if first != second || !strings.HasPrefix(first, "Mac mini ") {
		t.Fatal("simulated names ignored their profile or random source")
	}
}

func TestUCIdentityMigrationAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Device = config.Device{MachineID: "existing-machine", DeviceName: "Mac mini test", Model: "Macmini8,1"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDevice(cfg, ""); err != nil {
		t.Fatal(err)
	}
	guid := cfg.Device.UCGUID
	id, err := uuid.Parse(guid)
	if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		t.Fatal("new local GUID is not an RFC UUID v4")
	}
	if cfg.Device.MachineID != "existing-machine" {
		t.Fatal("migration replaced existing machine id")
	}
	cfg.ClearSession()
	if err := EnsureDevice(cfg, "Mac mini renamed"); err != nil {
		t.Fatal(err)
	}
	fresh, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Device.UCGUID != guid {
		t.Fatal("logout or rename changed UC GUID")
	}
	if err := EnsureDevice(fresh, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := uc.Decrypt(LoginUT(fresh.Device))
	if err != nil || !uc.ValidUTDID(raw) || LoginUT(fresh.Device) != APIUT(fresh.Device) {
		t.Fatal("login and API did not use the encrypted UTDID")
	}
	back, err := uc.Decrypt(APIGUID(fresh.Device))
	if err != nil || back != guid {
		t.Fatal("encrypted GUID does not match the saved UUID")
	}
	if strings.Contains(ClientInfoString(fresh.Device), raw) {
		t.Fatal("public client_info exposed the raw UTDID")
	}
	fresh.Device.LoginUT = "encrypted-official-utdid"
	if LoginUT(fresh.Device) != fresh.Device.LoginUT {
		t.Fatal("encrypted login identity ignored")
	}
}

func TestIdentitySaveFailureAndConcurrentStartup(t *testing.T) {
	root := t.TempDir()
	bad, err := config.Load(filepath.Join(root, "blocked", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "blocked"), []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	beforeBad := bad.DeviceSnapshot()
	if EnsureDevice(bad, "") == nil || bad.DeviceSnapshot() != beforeBad {
		t.Fatal("failed save partially changed identity")
	}
	cfg, _ := config.Load(filepath.Join(root, "good.json"))
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := EnsureDevice(cfg, ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	before := cfg.DeviceSnapshot()
	fresh, err := config.Load(cfg.Path())
	if err != nil || fresh.Device != before {
		t.Fatal("concurrent initialization did not persist one identity")
	}
}

func TestExistingIdentityAndSessionStayUnchanged(t *testing.T) {
	for _, complete := range []bool{false, true} {
		cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		want := config.Device{
			MachineID: "legacy-machine", UCGUID: "0123456789abcdef0123456789abcdef",
			WSGUID:  "test-official-business-identity",
			LoginUT: "test-encrypted-value", DeviceName: "Mac mini persisted",
			CreatedAt: "2026-01-01T00:00:00Z",
		}
		if complete {
			want.Model, want.Arch, want.Platform = "Macmini8,1", "x86_64", "darwin"
		}
		cfg.Device = want
		cfg.SetSession(map[string]string{"__pus": "test-cookie"}, "test-ticket", nil, "scan")
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
		if err := EnsureDevice(cfg, ""); err != nil {
			t.Fatal(err)
		}
		fresh, err := config.Load(cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		got := fresh.Device
		if got.MachineID != want.MachineID || got.UCGUID != want.UCGUID || got.WSGUID != want.WSGUID || got.LoginUT != want.LoginUT || got.DeviceName != want.DeviceName || got.CreatedAt != want.CreatedAt {
			t.Fatal("startup changed a persisted identity")
		}
		if fresh.Session.ServiceTicket != "test-ticket" || fresh.Session.Cookies["__pus"] != "test-cookie" {
			t.Fatal("startup changed the login session")
		}
	}
}

func TestLongNicknameKeepsModelAndUser(t *testing.T) {
	cfg, _ := config.Load(filepath.Join(t.TempDir(), "config.json"))
	model, username := strings.Repeat("机", 25), strings.Repeat("名", 25)
	if err := EnsureDevice(cfg, model+" "+username); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("机", 20) + "... " + strings.Repeat("名", 20) + "..."
	if cfg.Device.DeviceName != want {
		t.Fatalf("name=%q", cfg.Device.DeviceName)
	}
}

func TestPersistedChineseUsernameIsNotRepaired(t *testing.T) {
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Device = config.Device{
		MachineID: "existing-machine", UCGUID: "existing-guid",
		DeviceName: "Mac mini 我的账户", Model: "Macmini8,1",
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDevice(cfg, ""); err != nil {
		t.Fatal(err)
	}
	fresh, err := config.Load(cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Device != cfg.Device || fresh.Device.DeviceName != "Mac mini 我的账户" {
		t.Fatal("a valid Chinese username was replaced at startup")
	}
}

func TestPublicProfileOmitsEncryptedIdentity(t *testing.T) {
	d := config.Device{LoginUT: "test-private-encrypted-identity", WSGUID: "test-private-business-identity", MachineID: "legacy-id", DeviceName: "Mac mini test"}
	public := PublicProfile(d)
	if public.LoginUT != "" || public.WSGUID != "" || public.MachineID != d.MachineID || d.LoginUT == "" || d.WSGUID == "" {
		t.Fatal("device display must omit encrypted credentials without changing the stored device")
	}
	if strings.Contains(DebugString(d), d.LoginUT) || strings.Contains(DebugString(d), d.MachineID) {
		t.Fatal("private device identifier in debug string")
	}
}

func TestOfficialIdentitiesHaveSeparateScopes(t *testing.T) {
	d := config.Device{UCGUID: "local-guid", WSGUID: "official-api-value", LoginUT: "official-encrypted-utdid"}
	if APIUT(d) != d.LoginUT || LoginUT(d) != d.LoginUT || APIGUID(d) != d.WSGUID {
		t.Fatal("encrypted UTDID and encrypted local GUID were interchanged")
	}
	d.LoginUT = ""
	if LoginUT(d) != d.UCGUID || APIUT(d) != d.UCGUID || APIGUID(d) != d.WSGUID {
		t.Fatal("compatibility fallback incorrectly used encrypted GUID as UTDID")
	}
}

func TestEnsureDeviceRejectsImplausibleNickname(t *testing.T) {
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"Mozilla/5.0 (Macintosh)", "Mac Mozilla/5.0", "陈的MacBook Pro", "laptop"} {
		if err := EnsureDevice(cfg, bad); err == nil {
			t.Errorf("EnsureDevice accepted %q", bad)
		}
	}
	if err := EnsureDevice(cfg, "MacBook Pro chen"); err != nil {
		t.Fatal(err)
	}
	if cfg.Device.DeviceName != "MacBook Pro chen" {
		t.Fatalf("name=%q", cfg.Device.DeviceName)
	}
}
