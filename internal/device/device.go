// Package device builds device identity for Quark PC client compatibility.
//
// Official reverse (renderer module 85297):
//
//	system_profiler SPHardwareDataType → "Model Name: MacBook Pro"
//	os.userInfo().username → "chen"
//	deviceName = `${ModelName} ${username}`  // note the SPACE
//	// fallback: `Mac ${username}`
//	// each part truncated to 20 runes
package device

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math/big"
	mrand "math/rand"
	"net/http"
	"os/user"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/demobuild"
	"github.com/ButterFuture/GoQuark/internal/uc"
	"github.com/google/uuid"
)

// Crockford base32 alphabet (OpenUTDID-style machine id).
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

const ClientVersion = "3.24.0"

// useRealDeviceName enables host hardware and account names for newly generated
// device nicknames. Keep it off to use the simulated PC profile by default.
// Existing saved names and explicit --nickname values keep their priority.
const useRealDeviceName = false

// SessionUA is the one User-Agent of the session: API, login, CDN, uploads
// and the "ua" field of reports all carry it. The session transport sets it
// on every request, so no other UA can leave on a Quark connection.
const SessionUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) quark-cloud-drive/3.24.0 Chrome/112.0.5615.165 Electron/24.1.3.8 Safari/537.36 Channel/pckk_information_ch"

// Origin and Referer are the pan site on every host, without a trailing
// slash: drive-pc.quark.cn answers any other Origin with 403 "Invalid CORS
// request". Sec-Fetch-Site is cross-site on every host all the same.
const (
	Origin         = "https://pan.quark.cn"
	Referer        = Origin
	AcceptLanguage = "zh-CN,zh;q=0.9"
	AcceptEncoding = "gzip, deflate, br"
)

// SetBrowserHeaders describes the macOS renderer making a JSON fetch. The
// session transport decodes the encodings named here.
func SetBrowserHeaders(req *http.Request) {
	req.Header.Set("User-Agent", SessionUA)
	req.Header.Set("Accept-Encoding", AcceptEncoding)
	req.Header.Set("Accept-Language", AcceptLanguage)
	req.Header.Set("Sec-CH-UA", `"Not:A-Brand";v="99", "Chromium";v="112"`)
	req.Header.Set("Sec-CH-UA-Mobile", "?0")
	req.Header.Set("Sec-CH-UA-Platform", `"macOS"`)
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", Origin)
	req.Header.Set("Referer", Referer)
}

// APIUT and login use an encrypted UTDID, never QUARK_WSGUID (the encrypted
// local GUID). Keep the existing local fallback for profiles without a component.
func APIUT(d config.Device) string {
	return LoginUT(d)
}

func APIGUID(d config.Device) string {
	return d.WSGUID
}

// LoginUT keeps the encrypted UTDID separate from the encrypted local GUID.
// The stable GUID is a compatibility fallback for the app token API, not an
// implementation of Quark's security component.
func LoginUT(d config.Device) string {
	if d.LoginUT != "" {
		return d.LoginUT
	}
	return d.UCGUID
}

// MacModel is Apple hardware model identifier + marketing Model Name.
type MacModel struct {
	Identifier string // e.g. MacBookPro18,3
	Name       string // e.g. "MacBook Pro"  (system_profiler "Model Name")
	Arch       string // arm64 / x86_64
}

// Marketing names match `system_profiler SPHardwareDataType` "Model Name:" field.
var macModels = []MacModel{
	{"MacBookAir10,1", "MacBook Air", "arm64"},
	{"Mac14,2", "MacBook Air", "arm64"},
	{"Mac15,12", "MacBook Air", "arm64"},
	{"Mac15,13", "MacBook Air", "arm64"},
	{"MacBookPro18,1", "MacBook Pro", "arm64"},
	{"MacBookPro18,3", "MacBook Pro", "arm64"},
	{"Mac14,7", "MacBook Pro", "arm64"},
	{"Mac14,9", "MacBook Pro", "arm64"},
	{"Mac15,3", "MacBook Pro", "arm64"},
	{"Mac15,6", "MacBook Pro", "arm64"},
	{"Mac14,3", "Mac mini", "arm64"},
	{"Mac14,12", "Mac mini", "arm64"},
	{"Mac16,10", "Mac mini", "arm64"},
	{"iMac21,1", "iMac", "arm64"},
	{"Mac15,4", "iMac", "arm64"},
	{"Mac13,1", "Mac Studio", "arm64"},
	{"Mac14,13", "Mac Studio", "arm64"},
	{"MacBookPro16,1", "MacBook Pro", "x86_64"},
	{"MacBookAir9,1", "MacBook Air", "x86_64"},
	{"Macmini8,1", "Mac mini", "x86_64"},
}

var cnUsernames = []string{
	"chen", "li", "wang", "zhang", "liu", "yang", "huang", "zhao", "zhou", "wu",
	"xiaoming", "xiaohong", "dapeng", "yifan", "haoran", "zihan", "yuxuan",
}

var enUsernames = []string{
	"alex", "chris", "david", "emma", "jack", "james", "kevin", "leo",
	"lisa", "lucy", "mike", "nina", "ryan", "sam", "tom", "amy", "jason", "helen",
}

var osVersions = []string{
	"13.6.7", "14.4.1", "14.5", "14.6.1", "15.0", "15.1", "15.2", "15.3.1",
}

// EnsureDevice fills config.Device if missing, or repairs a bad device_name.
// nameOverride forces a custom device name (still truncated like official).
// Demo builds always use a host-stable fake identity (never product device).
func EnsureDevice(cfg *config.Config, nameOverride string) error {
	if demobuild.Enabled {
		return ensureDemoDevice(cfg, nameOverride)
	}
	if nameOverride != "" && !IsPlausibleDeviceName(nameOverride) {
		return fmt.Errorf("invalid device name %q: use the \"<model> <user>\" form, e.g. \"MacBook Pro chen\"", nameOverride)
	}
	return cfg.UpdateDevice(func(d *config.Device) error {
		rng := mrand.New(mrand.NewSource(time.Now().UnixNano()))
		model := macModels[rng.Intn(len(macModels))]
		var err error
		if d.MachineID == "" {
			d.MachineID, err = GenerateMachineID()
			if err != nil {
				return err
			}
		}
		if d.UCGUID == "" {
			d.UCGUID, err = generateUCGUID()
			if err != nil {
				return err
			}
		}
		if d.Model == "" {
			d.Model = model.Identifier
		}
		if nameOverride != "" {
			d.DeviceName = normalizeDeviceName(nameOverride)
		} else if !IsPlausibleDeviceName(d.DeviceName) {
			d.DeviceName = GenerateDeviceName(modelNameFromID(d.Model), rng)
		}
		if d.OSVersion == "" {
			d.OSVersion = osVersions[rng.Intn(len(osVersions))]
		}
		if d.Arch == "" {
			d.Arch = model.Arch
		}
		if d.Platform == "" {
			d.Platform = "darwin"
		}
		if d.CreatedAt == "" {
			d.CreatedAt = time.Now().Format(time.RFC3339)
		}
		// Existing identities are never rotated on login, rename or startup. The
		// encrypted UTDID itself is sufficient to recover client_info in memory;
		// no plaintext identity file or separate sidecar is necessary.
		if d.LoginUT == "" {
			raw, err := uc.NewUTDID()
			if err != nil {
				return err
			}
			d.LoginUT, err = uc.Encrypt(raw)
			if err != nil {
				return err
			}
		}
		if d.WSGUID == "" {
			d.WSGUID, err = uc.Encrypt(d.UCGUID)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func generateUCGUID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// GenerateMachineID creates a 24-char Crockford base32 ID (OpenUTDID-like).
func GenerateMachineID() (string, error) {
	raw := make([]byte, 15)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return encodeCrockford(raw), nil
}

func encodeCrockford(src []byte) string {
	var n big.Int
	n.SetBytes(src)
	out := make([]byte, 24)
	base := big.NewInt(32)
	mod := new(big.Int)
	for i := 23; i >= 0; i-- {
		n.DivMod(&n, base, mod)
		out[i] = crockford[mod.Int64()]
	}
	return string(out)
}

// GenerateDeviceName uses the simulated profile unless useRealDeviceName is
// enabled. Both modes keep the PC client's nickname shape:
//
//	`${Model Name} ${username}`  e.g. "MacBook Pro chen", "Mac mini lisa"
//
// Official truncates each part to 20 runes.
func GenerateDeviceName(modelName string, rng *mrand.Rand) string {
	if useRealDeviceName {
		return realDeviceName()
	}
	if rng == nil {
		rng = mrand.New(mrand.NewSource(time.Now().UnixNano()))
	}
	if modelName == "" {
		modelName = "MacBook Pro"
	}
	var username string
	if rng.Intn(10) < 6 {
		username = cnUsernames[rng.Intn(len(cnUsernames))]
	} else {
		username = enUsernames[rng.Intn(len(enUsernames))]
	}
	return clipPart(modelName) + " " + clipPart(username)
}

func realDeviceName() string {
	username := "用户"
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Username) != "" {
		username = u.Username
	}
	return systemDeviceName(runtime.GOOS, username, runHardwareCommand)
}

// Preserve the separating space when either part of a custom name is long.
func normalizeDeviceName(name string) string {
	parts := strings.Fields(name)
	if len(parts) < 2 {
		return clipPart(name)
	}
	return clipPart(strings.Join(parts[:len(parts)-1], " ")) + " " + clipPart(parts[len(parts)-1])
}

// IsPlausibleDeviceName reports whether name looks like official "Model user" form.
func IsPlausibleDeviceName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	// UA leak
	if strings.Contains(name, "Mozilla/") || strings.Contains(name, "AppleWebKit") {
		return false
	}
	// Old Chinese ComputerName style we used before: "陈的MacBook Pro"
	// A real username may contain 的; only reject that prefix on the model.
	first := strings.Fields(name)[0]
	if strings.Contains(first, "的Mac") || strings.Contains(first, "的iMac") {
		return false
	}
	// Official form has a space between model and user (except bare fallback "Mac user" still has space)
	if !strings.Contains(name, " ") {
		// bare "Mac mini" without user is acceptable (seen in real device list)
		return strings.HasPrefix(name, "Mac") || strings.HasPrefix(name, "iMac")
	}
	return true
}

func clipPart(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if utf8.RuneCountInString(s) <= 20 {
		return s
	}
	r := []rune(s)
	return string(r[:20]) + "..."
}

func modelNameFromID(id string) string {
	for _, model := range macModels {
		if model.Identifier == id {
			return model.Name
		}
	}
	return "MacBook Pro"
}

// ClientInfoString matches official getClientInfo() join format (backtick-separated).
func ClientInfoString(d config.Device) string {
	// Public diagnostics retain the shape without disclosing the raw UTDID.
	return uc.NewClientInfo(d.Platform, "").String()
}

// UA builds Electron PC client User-Agent on Mac.
// Must NOT be used as device display name — that is mi/deviceName.
func UA(d config.Device) string {
	_ = d
	return SessionUA
}

// SeedFromMachine returns a deterministic seed from machine id (for tests).
func SeedFromMachine(id string) int64 {
	if len(id) < 8 {
		return time.Now().UnixNano()
	}
	return int64(binary.BigEndian.Uint64([]byte(id[:8])))
}

// PublicProfile omits official security-component values from device displays.
func PublicProfile(d config.Device) config.Device {
	d.LoginUT = ""
	d.WSGUID = ""
	return d
}

// DebugString omits private device identifiers.
func DebugString(d config.Device) string {
	return fmt.Sprintf("%s | %s", d.DeviceName, d.Model)
}
