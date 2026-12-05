// Package uc implements the PC client identity and signed request protocols.
package uc

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const Number = 13801

const Salt = "qBAvyeFk9uNJfd17"

// Param preserves insertion order for JavaScript-compatible form encoding.
type Param struct {
	Key string
	Val any
}

type Params []Param

func compareUTF16(a, b string) int {
	ua := utf16.Encode([]rune(a))
	ub := utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			if ua[i] < ub[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(ua) < len(ub):
		return -1
	case len(ua) > len(ub):
		return 1
	default:
		return 0
	}
}

func SortParams(p Params) Params {
	out := make(Params, len(p))
	copy(out, p)
	sort.SliceStable(out, func(i, j int) bool {
		return compareUTF16(out[i].Key, out[j].Key) < 0
	})
	return out
}

func stringifyValue(key string, v any) (string, error) {
	switch t := v.(type) {
	case nil:
		return "null", nil
	case string:
		if !utf8.ValidString(t) {
			return "", fmt.Errorf("uc: invalid UTF-8 value for key %q", key)
		}
		return t, nil
	case bool:
		if t {
			return "true", nil
		}
		return "false", nil
	case int:
		return strconv.FormatInt(int64(t), 10), nil
	case int8:
		return strconv.FormatInt(int64(t), 10), nil
	case int16:
		return strconv.FormatInt(int64(t), 10), nil
	case int32:
		return strconv.FormatInt(int64(t), 10), nil
	case int64:
		return strconv.FormatInt(t, 10), nil
	case uint:
		return strconv.FormatUint(uint64(t), 10), nil
	case uint8:
		return strconv.FormatUint(uint64(t), 10), nil
	case uint16:
		return strconv.FormatUint(uint64(t), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(t), 10), nil
	case uint64:
		return strconv.FormatUint(t, 10), nil
	case float64:
		return formatJSNumber(t), nil
	default:
		return "", fmt.Errorf("sign: unsupported value type %T for key %q", v, key)
	}
}

func formatJSNumber(f float64) string {
	if f != f { // NaN
		return "NaN"
	}
	if f > 1.7976931348623157e308 { // +Inf
		return "Infinity"
	}
	if f < -1.7976931348623157e308 { // -Inf
		return "-Infinity"
	}
	if f == 0 {
		return "0"
	}
	neg := f < 0
	if neg {
		f = -f
	}
	sci := strconv.FormatFloat(f, 'e', -1, 64)
	ePos := strings.IndexByte(sci, 'e')
	mant := sci[:ePos]
	exp, err := strconv.Atoi(sci[ePos+1:])
	if err != nil {
		return sci
	}
	digits := strings.Replace(mant, ".", "", 1)
	k := len(digits)
	n := exp + 1
	var out string
	switch {
	case k <= n && n <= 21:
		out = digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		out = digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		out = "0." + strings.Repeat("0", -n) + digits
	default:
		expStr := strconv.Itoa(n - 1)
		if n-1 >= 0 {
			expStr = "+" + expStr
		}
		if k == 1 {
			out = digits + "e" + expStr
		} else {
			out = digits[:1] + "." + digits[1:] + "e" + expStr
		}
	}
	if neg {
		return "-" + out
	}
	return out
}

// SignContent sorts UTF-16 keys and preserves zero, false and empty strings.
func SignContent(p Params) (string, error) {
	var sb strings.Builder
	for _, param := range SortParams(p) {
		if !utf8.ValidString(param.Key) {
			return "", fmt.Errorf("uc: invalid UTF-8 key")
		}
		if param.Val == nil {
			continue
		}
		s, err := stringifyValue(param.Key, param.Val)
		if err != nil {
			return "", err
		}
		sb.WriteString(param.Key)
		sb.WriteByte('=')
		sb.WriteString(s)
	}
	return sb.String(), nil
}

func UCInput(p Params) (string, error) {
	content, err := SignContent(p)
	if err != nil {
		return "", err
	}
	return content + Salt, nil
}

// EncodeURIComponent uses percent-encoded UTF-8 and %20 for spaces.
func EncodeURIComponent(s string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"
	const hexDigit = "0123456789ABCDEF"
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r < utf8.RuneSelf && strings.IndexByte(unreserved, byte(r)) >= 0 {
			sb.WriteByte(byte(r))
			continue
		}
		if r == utf8.RuneError {
			sb.WriteString("%EF%BF%BD")
			continue
		}
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], r)
		for _, b := range buf[:n] {
			sb.WriteByte('%')
			sb.WriteByte(hexDigit[b>>4])
			sb.WriteByte(hexDigit[b&0x0f])
		}
	}
	return sb.String()
}

func FormEncode(p Params) (string, error) {
	var sb strings.Builder
	first := true
	for _, param := range p {
		if !utf8.ValidString(param.Key) {
			return "", fmt.Errorf("uc: invalid UTF-8 key")
		}
		if param.Val == nil {
			continue
		}
		s, err := stringifyValue(param.Key, param.Val)
		if err != nil {
			return "", err
		}
		if !first {
			sb.WriteByte('&')
		}
		first = false
		sb.WriteString(EncodeURIComponent(param.Key))
		sb.WriteByte('=')
		sb.WriteString(EncodeURIComponent(s))
	}
	return sb.String(), nil
}

// UtokenInput signs sorted values and appends the timestamp, without UC salt.
func UtokenInput(p Params, timestamp string) (string, error) {
	rest := make(Params, 0, len(p))
	for _, param := range p {
		if param.Key == "timestamp" {
			continue
		}
		rest = append(rest, param)
	}
	var sb strings.Builder
	for _, param := range SortParams(rest) {
		if !utf8.ValidString(param.Key) {
			return "", fmt.Errorf("uc: invalid UTF-8 key")
		}
		s, err := stringifyValue(param.Key, param.Val)
		if err != nil {
			return "", err
		}
		sb.WriteString(s)
	}
	sb.WriteString(timestamp)
	return sb.String(), nil
}

// ClientInfo is the official fourteen-field profile; Utdid is the raw identifier.
type ClientInfo struct {
	IP             string // ip：空
	Machine        string // machine：空
	IMEI           string // imei：空
	IMSI           string // imsi：空
	SN             string // sn：空
	AppName        string // app_name：固定 "quark-cloud-drive"
	OS             string // os：平台小写，如 "darwin"、"win32"
	MAC            string // mac：空
	IDFA           string // idfa：空
	Utdid          string // utdid：原始设备标识值
	Port           string // port：空
	GameID         string // game_id：空
	NetType        string // net_type：固定 "wifi"
	ClientIdentity string // client_identity：固定 "netdiskweb"
}

func NewClientInfo(os, utdid string) ClientInfo {
	return ClientInfo{
		AppName:        "quark-cloud-drive",
		OS:             os,
		Utdid:          utdid,
		NetType:        "wifi",
		ClientIdentity: "netdiskweb",
	}
}

func (c ClientInfo) String() string {
	parts := []string{
		"ip:" + c.IP,
		"machine:" + c.Machine,
		"imei:" + c.IMEI,
		"imsi:" + c.IMSI,
		"sn:" + c.SN,
		"app_name:" + c.AppName,
		"os:" + c.OS,
		"mac:" + c.MAC,
		"idfa:" + c.IDFA,
		"utdid:" + c.Utdid,
		"port:" + c.Port,
		"game_id:" + c.GameID,
		"net_type:" + c.NetType,
		"client_identity:" + c.ClientIdentity,
	}
	return strings.Join(parts, "`")
}
