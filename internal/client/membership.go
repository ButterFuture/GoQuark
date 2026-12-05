package client

import (
	"context"
	"strings"

	"github.com/ButterFuture/GoQuark/internal/config"
)

// DownloadConcurrency is how many parts of one file download at once. A
// per-call value, else the configured `concurrency`, is used as given (up to
// config.MaxConcurrency) for any account. Without either, the membership
// decides: the member endpoint is read once per client/session, so CLI and
// the background service do not depend on a TUI userinfo fetch first, and a
// missing or unrecognised membership takes the ordinary four-worker limit.
func (c *Client) DownloadConcurrency(ctx context.Context, requested int) int {
	if requested > 0 {
		return min(requested, config.MaxConcurrency)
	}
	if n := c.cfg.Concurrency; n > 0 {
		return min(n, config.MaxConcurrency)
	}
	c.memberOnce.Do(func() {
		c.memberLimit = 4
		if !c.cfg.HasSessionCookie() {
			return
		}
		out, err := c.DoJSONCtx(ctx, "GET", DriveDomain+"/1/clouddrive/member", nil, nil)
		if err != nil {
			return
		}
		data, _ := out["data"].(map[string]any)
		member, _ := data["member_type"].(string)
		switch strings.ToUpper(member) {
		case "VIP", "Z_VIP", "SUPER_VIP", "SVIP":
			c.memberLimit = 12
		}
	})
	return c.memberLimit
}
