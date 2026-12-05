package device

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/text/encoding/unicode"
)

func TestSystemDeviceName(t *testing.T) {
	wmic, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("\r\nManufacturer=测试厂商\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, goos, username string
		output               []byte
		fail                 bool
		command              []string
		want                 string
	}{
		{"mac", "darwin", "actual-user", []byte("Hardware:\n  Model Name: Mac Studio\n  Model Identifier: Mac14,13"), false, []string{"system_profiler", "SPHardwareDataType"}, "Mac Studio actual-user"},
		{"mac command failed", "darwin", "actual-user", nil, true, []string{"system_profiler", "SPHardwareDataType"}, "Mac actual-user"},
		{"mac missing model", "darwin", "", []byte("Model Identifier: Mac14,13"), false, []string{"system_profiler", "SPHardwareDataType"}, "Mac 用户"},
		{"windows", "windows", "Alice", []byte("\r\nManufacturer=Example Manufacturer\r\n"), false, []string{"wmic", "computersystem", "get", "Manufacturer", "/format:list"}, "Example Manufacturer Alice"},
		{"windows utf16", "windows", "Alice", wmic, false, []string{"wmic", "computersystem", "get", "Manufacturer", "/format:list"}, "测试厂商 Alice"},
		{"windows without wmic", "windows", "Alice", nil, true, []string{"wmic", "computersystem", "get", "Manufacturer", "/format:list"}, "Windows Alice"},
		{"linux", "linux", "someone", nil, false, nil, "Linux someone"},
		{"truncate parts", "darwin", strings.Repeat("名", 24), []byte("Model Name: " + strings.Repeat("机", 24)), false, []string{"system_profiler", "SPHardwareDataType"}, strings.Repeat("机", 20) + "... " + strings.Repeat("名", 20) + "..."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var called []string
			got := systemDeviceName(tc.goos, tc.username, func(name string, args ...string) ([]byte, error) {
				called = append([]string{name}, args...)
				if tc.fail {
					return nil, errors.New("unavailable")
				}
				return tc.output, nil
			})
			if got != tc.want || !reflect.DeepEqual(called, tc.command) {
				t.Fatalf("name=%q command=%v", got, called)
			}
		})
	}
}
