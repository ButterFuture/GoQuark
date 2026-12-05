package uc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestUCRequestResponse(t *testing.T) {
	var requestIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "text/plain" {
			t.Error("wrong request method or content type")
		}
		encoded, _ := io.ReadAll(r.Body)
		plain, err := Decrypt(string(encoded))
		if err != nil {
			t.Error(err)
			return
		}
		if !strings.HasPrefix(plain, "method=account.getProfileByServiceTicket&need_unaudited=true&service_ticket=") {
			t.Error("incorrect form order")
		}
		form, _ := url.ParseQuery(plain)
		id, err := uuid.Parse(form.Get("request_id"))
		if err != nil || id.Version() != 4 {
			t.Error("missing per-request UUID")
		}
		requestIDs = append(requestIDs, form.Get("request_id"))
		if form.Get("client_id") != "573" || form.Get("v") != "1.2" || form.Get("service_ticket") != "synthetic+ticket &" || form.Get("client_info") != "synthetic-client-info" {
			t.Error("incorrect signed fields")
		}
		params := Params{}
		for k, vs := range form {
			if k != "sign" {
				params = append(params, Param{k, vs[0]})
			}
		}
		input, _ := UCInput(params)
		if Sign(input) != form.Get("sign") {
			t.Error("signature does not cover the transmitted fields")
		}
		response, _ := Encrypt(`{"status":20000,"data":{"nickname":"test"}}`)
		w.Write([]byte(response))
	}))
	defer server.Close()
	c := NewClient(server.Client(), "synthetic-client-info")
	c.ucURL = server.URL
	for range 2 {
		result, err := c.GetProfileByServiceTicket(context.Background(), "synthetic+ticket &")
		if err != nil || result["data"].(map[string]any)["nickname"] != "test" {
			t.Fatalf("response: %v %v", result, err)
		}
	}
	if len(requestIDs) != 2 || requestIDs[0] == requestIDs[1] {
		t.Fatal("request_id was reused")
	}
}

func TestUtokenSignedQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "POST" || q.Get("timestamp") == "caller-timestamp" || q.Get("sign") == "caller-sign" {
			t.Error("caller replaced generated fields")
		}
		if q.Get("url") != "中文 a+b&c=d" || q.Get("zero") != "0" || q.Get("flag") != "false" {
			t.Error("query value differs from signed input")
		}
		params := Params{}
		for k, vs := range q {
			if k != "sign" && k != "timestamp" {
				params = append(params, Param{k, vs[0]})
			}
		}
		input, _ := UtokenInput(params, q.Get("timestamp"))
		if Sign(input) != q.Get("sign") {
			t.Error("utoken signature mismatch")
		}
		if strings.Contains(r.URL.RawQuery, "+") {
			t.Error("form used + instead of %20")
		}
		io.WriteString(w, `{"data":{"value":"synthetic-token"}}`)
	}))
	defer server.Close()
	c := NewClient(server.Client(), "")
	c.utokenBase = server.URL
	value, err := c.UtokenCreate(context.Background(), Params{{"url", "replaced"}, {"url", "中文 a+b&c=d"}, {"timestamp", "caller-timestamp"}, {"sign", "caller-sign"}, {"zero", 0}, {"flag", false}})
	if err != nil || value != "synthetic-token" {
		t.Fatalf("create: %s %v", value, err)
	}
}

type doFunc func(*http.Request) (*http.Response, error)

func (f doFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestRequestErrors(t *testing.T) {
	c := NewClient(doFunc(func(r *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: r.URL.String(), Err: context.Canceled}
	}), "synthetic-client-info")
	_, err := c.UtokenParse(context.Background(), Params{{"clipboard", "do-not-print-this"}})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "do-not-print-this") || strings.Contains(err.Error(), "sign=") {
		t.Fatalf("unsafe request error: %v", err)
	}
	for _, tc := range []struct {
		body      string
		encrypted bool
	}{
		{`{"status":20001,"message":"do-not-print-this"}`, true},
		{"invalid encrypted response", false},
		{strings.Repeat("x", (4<<20)+1), false},
	} {
		body := tc.body
		if tc.encrypted {
			body, _ = Encrypt(body)
		}
		c.http = doFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		_, err := c.Call(context.Background(), "test.method", nil)
		if err == nil || strings.Contains(err.Error(), "do-not-print-this") {
			t.Fatalf("invalid response accepted or leaked: %v", err)
		}
	}
}
