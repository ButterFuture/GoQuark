package client

import (
	"context"
	"errors"
	"net/http"

	"github.com/ButterFuture/GoQuark/internal/device"
	"github.com/ButterFuture/GoQuark/internal/uc"
)

// UC shares the regular PC transport, cookie rotation and persisted identity.
// No official application, helper process or separate identity file is needed.
func (c *Client) UC() (*uc.Client, error) {
	if err := device.EnsureDevice(c.cfg, ""); err != nil {
		return nil, err
	}
	d := c.cfg.DeviceSnapshot()
	raw, err := uc.Decrypt(d.LoginUT)
	if err != nil || !uc.ValidUTDID(raw) {
		return nil, errors.New("uc: saved login identity is not a supported UTDID")
	}
	return uc.NewClient(ucSession{c}, uc.NewClientInfo(d.Platform, raw).String()), nil
}

type ucSession struct{ c *Client }

func (s ucSession) Do(req *http.Request) (*http.Response, error) {
	s.c.setCommon(req)
	h := *s.c.api
	// Signed query parameters and encrypted tickets are not forwarded through
	// redirects; the protocol endpoints do not require them.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := h.Do(req)
	if err == nil {
		s.c.ingestCookies(resp)
	}
	return resp, err
}

// UCProfile retrieves the separate userInfo.sToken; the QR service ticket is
// exclusively for panLogin and is never substituted here.
func (c *Client) UCProfile(ctx context.Context) (map[string]any, error) {
	if err := c.cfg.RequireLogin(); err != nil {
		return nil, err
	}
	u, err := c.UC()
	if err != nil {
		return nil, err
	}
	account, err := c.DoJSONCtx(ctx, http.MethodGet, PanDomain+"/desktop/account/userinfo", nil, nil)
	if err != nil {
		return nil, err
	}
	ticket := userSToken(account, 0)
	if ticket == "" {
		return nil, errors.New("uc: account response has no userInfo.sToken")
	}
	return u.GetProfileByServiceTicket(ctx, ticket)
}

func (c *Client) Utoken(ctx context.Context, action, value, shareSecret string) (map[string]any, error) {
	if value == "" {
		return nil, errors.New("utoken: content is required")
	}
	var params uc.Params
	switch action {
	case "create":
		params = uc.Params{{Key: "url", Val: value}}
	case "parse":
		params = uc.Params{{Key: "app", Val: "QUARK"}, {Key: "identifier", Val: "!"}, {Key: "clipboard", Val: value}}
	default:
		return nil, errors.New("utoken: action must be create or parse")
	}
	if shareSecret != "" {
		params = append(params, uc.Param{Key: "shareSecret", Val: shareSecret})
	}
	u, err := c.UC()
	if err != nil {
		return nil, err
	}
	if action == "parse" {
		return u.UtokenParse(ctx, params)
	}
	token, err := u.UtokenCreate(ctx, params)
	if err != nil {
		return nil, err
	}
	return map[string]any{"value": token}, nil
}

func userSToken(value any, depth int) string {
	if depth > 8 {
		return ""
	}
	switch v := value.(type) {
	case map[string]any:
		if s, ok := v["sToken"].(string); ok && s != "" {
			return s
		}
		for _, key := range []string{"data", "members", "userInfo", "user_info"} {
			if s := userSToken(v[key], depth+1); s != "" {
				return s
			}
		}
	case []any:
		for _, member := range v {
			if s := userSToken(member, depth+1); s != "" {
				return s
			}
		}
	}
	return ""
}
