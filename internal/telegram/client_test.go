package telegram

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testClient(handler func(*http.Request) (int, string)) *Client {
	return &Client{Token: "123:fake", HTTP: &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		status, body := handler(req)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}}
}

func TestErrorDescriptionAndRedaction(t *testing.T) {
	c := testClient(func(*http.Request) (int, string) {
		return 400, `{"ok":false,"description":"Bad Request: bad token 123:fake here"}`
	})
	_, err := c.Call("sendMessage", nil)
	if err == nil || !strings.Contains(err.Error(), "Bad Request") || !strings.Contains(err.Error(), "[redacted]") || strings.Contains(err.Error(), "123:fake") {
		t.Fatalf("unexpected error: %v", err)
	}
	if IsPermanent(err) {
		t.Fatal("a generic bad request is not permanent")
	}
}

func TestPermanentErrors(t *testing.T) {
	for _, tc := range []struct {
		err       *Error
		permanent bool
	}{
		{&Error{Status: 403}, true},
		{&Error{Status: 400, Description: "Bad Request: message thread not found"}, true},
		{&Error{Status: 400, Description: "Bad Request: group chat was upgraded", MigrateTo: -100}, false},
		{&Error{Status: 429}, false},
		{&Error{Status: 502}, false},
	} {
		if IsPermanent(tc.err) != tc.permanent {
			t.Fatalf("IsPermanent(%v) != %v", tc.err, tc.permanent)
		}
	}
}

func TestUpdates(t *testing.T) {
	c := testClient(func(req *http.Request) (int, string) {
		if req.URL.Path != "/bot123:fake/getUpdates" || req.FormValue("offset") != "25" || req.FormValue("timeout") != "20" {
			t.Fatal("invalid polling request")
		}
		return 200, `{"ok":true,"result":[{"update_id":26,"message":{"chat":{"type":"private","id":42},"from":{"id":42},"text":"/list"}}]}`
	})
	updates, err := c.GetUpdates(25, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 1 || updates[0].ID != 26 || updates[0].Message.From.ID != 42 || updates[0].Message.Text != "/list" {
		t.Fatal(updates)
	}
}

func TestValidID(t *testing.T) {
	for value, positive := range map[string]bool{"42": true, "-100": false} {
		if !ValidID(value, positive) || ValidID(value, !positive) {
			t.Fatalf("ValidID(%q)", value)
		}
	}
	for _, bad := range []string{"", "0", "042", "+42", "4.2", "abc"} {
		if ValidID(bad, true) || ValidID(bad, false) {
			t.Fatalf("accepted %q", bad)
		}
	}
}
