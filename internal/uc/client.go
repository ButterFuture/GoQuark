package uc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client uses the caller's transport and session, without another connection
// pool or identity store: there is no built-in HTTP client, so requests can
// only leave through the session the caller passes in. The raw identifier is
// held only in clientInfo.
type Client struct {
	http              Doer
	clientInfo        string
	ucURL, utokenBase string
}

func NewClient(httpClient Doer, info string) *Client {
	return &Client{http: httpClient, clientInfo: info,
		ucURL: "https://access-open.quark.cn/wsg_access", utokenBase: "https://utoken2.uc.cn"}
}

var errNoSession = errors.New("uc: no session HTTP client")

type StatusError struct{ Status int }

func (e *StatusError) Error() string { return fmt.Sprintf("uc: server status %d", e.Status) }

// normalize mirrors assignment to a JavaScript object: the last value wins,
// while the first insertion determines the key's position in the form.
func normalize(params Params) Params {
	out := make(Params, 0, len(params))
	positions := make(map[string]int, len(params))
	for _, p := range params {
		if i, ok := positions[p.Key]; ok {
			out[i] = p
		} else {
			positions[p.Key] = len(out)
			out = append(out, p)
		}
	}
	return out
}

func (c *Client) Call(ctx context.Context, method string, data Params) (map[string]any, error) {
	if method == "" || c.clientInfo == "" {
		return nil, errors.New("uc: method and client_info are required")
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	params := Params{{Key: "method", Val: method}}
	for _, p := range normalize(data) {
		switch p.Key {
		case "method", "request_id", "client_info", "client_id", "v", "sign":
			continue
		}
		params = append(params, p)
	}
	params = append(params, Param{"request_id", id.String()}, Param{"client_info", c.clientInfo}, Param{"client_id", 573}, Param{"v", "1.2"})
	input, err := UCInput(params)
	if err != nil {
		return nil, err
	}
	params = append(params, Param{"sign", Sign(input)})
	form, err := FormEncode(params)
	if err != nil {
		return nil, err
	}
	encrypted, err := Encrypt(form)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ucURL, strings.NewReader(encrypted))
	if err != nil {
		return nil, errors.New("uc: invalid endpoint")
	}
	req.Header.Set("Content-Type", "text/plain")
	body, err := c.send(req)
	if err != nil {
		return nil, err
	}
	plain, err := Decrypt(string(body))
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if json.Unmarshal([]byte(plain), &result) != nil {
		return nil, errors.New("uc: invalid decrypted JSON response")
	}
	status, ok := result["status"].(float64)
	if !ok || status != 20000 {
		code := -1
		if ok {
			code = int(status)
		}
		return nil, &StatusError{Status: code}
	}
	return result, nil
}

func (c *Client) GetProfileByServiceTicket(ctx context.Context, ticket string) (map[string]any, error) {
	if ticket == "" {
		return nil, errors.New("uc: userInfo.sToken is unavailable")
	}
	return c.Call(ctx, "account.getProfileByServiceTicket", Params{{"need_unaudited", true}, {"service_ticket", ticket}})
}

// UtokenCreate accepts the official create fields (url, nickname, imageUrl,
// etc.). UtokenParse accepts clipboard, app, identifier and any shareSecret
// supplied by the caller; no unknown or redacted secret is invented here.
func (c *Client) UtokenCreate(ctx context.Context, params Params) (string, error) {
	data, err := c.postUtoken(ctx, "/utoken/v2/create", params)
	if err != nil {
		return "", err
	}
	value, _ := data["value"].(string)
	if value == "" {
		return "", errors.New("uc: utoken response has no data.value")
	}
	return value, nil
}

func (c *Client) UtokenParse(ctx context.Context, params Params) (map[string]any, error) {
	return c.postUtoken(ctx, "/utoken/v2/parse", params)
}

func (c *Client) postUtoken(ctx context.Context, path string, data Params) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	params := make(Params, 0, len(data)+2)
	for _, p := range normalize(data) {
		if p.Key == "timestamp" || p.Key == "sign" {
			continue
		}
		if p.Val == nil {
			p.Val = "null"
		}
		params = append(params, p)
	}
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	input, err := UtokenInput(params, ts)
	if err != nil {
		return nil, err
	}
	params = append(params, Param{"timestamp", ts}, Param{"sign", Sign(input)})
	query, err := FormEncode(params)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.utokenBase+path+"?"+query, nil)
	if err != nil {
		return nil, errors.New("uc: invalid utoken endpoint")
	}
	body, err := c.send(req)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if json.Unmarshal(body, &result) != nil {
		return nil, errors.New("uc: invalid utoken JSON response")
	}
	// This endpoint's contract returns data directly; it does not use the
	// encrypted UC API's status=20000 success condition.
	dataObject, ok := result["data"].(map[string]any)
	if !ok {
		return nil, errors.New("uc: utoken response has no data object")
	}
	return dataObject, nil
}

func (c *Client) send(req *http.Request) ([]byte, error) {
	if c.http == nil {
		return nil, errNoSession
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// net/http's URL error contains signed query parameters. Keep the cause
		// for errors.Is(context.Canceled), without printing credentials.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("uc: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("uc: HTTP status %d", resp.StatusCode)
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("uc: reading response: %w", err)
	}
	if len(body) > limit {
		return nil, errors.New("uc: response exceeds 4 MiB")
	}
	return body, nil
}
