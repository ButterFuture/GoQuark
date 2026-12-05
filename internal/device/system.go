package device

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/text/encoding/unicode"
)

// Hardware queries only run when a name is missing or invalid. A slow or
// unavailable platform utility must not hold up login or startup indefinitely.
func runHardwareCommand(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	return cmd.Output()
}

func systemDeviceName(goos, username string, run func(string, ...string) ([]byte, error)) string {
	model, key := "", ""
	fallback := "Linux"
	var out []byte
	var err error
	switch goos {
	case "darwin":
		fallback, key = "Mac", "Model Name:"
		out, err = run("system_profiler", "SPHardwareDataType")
	case "windows":
		fallback, key = "Windows", "Manufacturer="
		out, err = run("wmic", "computersystem", "get", "Manufacturer", "/format:list")
	}
	if err == nil && key != "" {
		// WMIC can emit UTF-16LE when redirected, rather than UTF-8.
		if len(out) >= 2 && (out[0] == 0xff && out[1] == 0xfe || out[0] == 0xfe && out[1] == 0xff) {
			out, err = unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(out)
		}
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				if value, ok := strings.CutPrefix(strings.TrimSpace(line), key); ok {
					model = strings.TrimSpace(value)
					break
				}
			}
		}
	}
	if model == "" {
		model = fallback
	}
	if strings.TrimSpace(username) == "" {
		username = "用户"
	}
	return clipPart(model) + " " + clipPart(username)
}
