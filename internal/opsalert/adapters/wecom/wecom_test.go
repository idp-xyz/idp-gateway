package wecom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testKey = "00000000-test-key-not-real"

func sender(t *testing.T, address string) *Sender {
	t.Helper()
	hook, err := ParseWebhook(address + path + "?key=" + testKey + "\n")
	if err != nil {
		t.Fatal(err)
	}
	return New(func() (Webhook, error) { return hook, nil })
}

func TestTheMessageHasTheDocumentedShape(t *testing.T) {
	var got struct {
		MsgType  string `json:"msgtype"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
	}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != path || r.URL.Query().Get("key") != testKey || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s %q", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
		if strings.Contains(string(raw), `\u003c`) {
			t.Error("the markup is escaped in the body")
		}
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer stub.Close()
	if err := sender(t, stub.URL).Send(context.Background(), "### 网关\n> <font color=\"info\">好</font>"); err != nil {
		t.Fatal(err)
	}
	if got.MsgType != "markdown" || got.Markdown.Content != "### 网关\n> <font color=\"info\">好</font>" {
		t.Fatalf("%+v", got)
	}
}

func TestEverythingButErrcodeZeroIsAFailureAndNoErrorCarriesTheAddress(t *testing.T) {
	elsewhere := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere++
		_, _ = io.WriteString(w, `{"errcode":0}`)
	}))
	defer other.Close()
	answers := map[string]http.HandlerFunc{
		"refused by the robot": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"errcode":93000,"errmsg":"%s from ip 203.0.113.9"}`, testKey)
		},
		"too many messages":     func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"errcode":45009}`) },
		"HTTP 500":              func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
		"a page instead":        func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `<html>login</html>`) },
		"JSON without errcode":  func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) },
		"a redirect elsewhere":  func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/?"+r.URL.RawQuery, 307) },
		"the connection breaks": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	}
	for name, h := range answers {
		stub := httptest.NewServer(h)
		err := sender(t, stub.URL).Send(context.Background(), "x")
		stub.Close()
		if err == nil {
			t.Errorf("%s: counted as sent", name)
			continue
		}
		if said := err.Error(); strings.Contains(said, testKey) || strings.Contains(said, path) || strings.Contains(said, "203.0.113.9") {
			t.Errorf("%s: the error gives it away: %s", name, said)
		}
	}
	if elsewhere != 0 {
		t.Error("the redirect was followed: the key went to another host")
	}
	// 没有人听的端口：net/http 的 url.Error 里本来有整个地址。
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + l.Addr().String()
	l.Close()
	if err := sender(t, address).Send(context.Background(), "x"); err == nil || strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), path) {
		t.Errorf("nobody listening: %v", err)
	}
}

func TestOnlyTheRobotsOwnAddressIsAccepted(t *testing.T) {
	good := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + testKey
	hook, err := ParseWebhook(good + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if said := fmt.Sprintf("%v %+v %#v %s", hook, hook, hook, hook); strings.Contains(said, testKey) {
		t.Errorf("printing the address shows it: %s", said)
	}
	for _, bad := range []string{"", testKey, "http://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + testKey,
		"https://qyapi.weixin.qq.com.example/cgi-bin/webhook/send?key=" + testKey, "https://qyapi.weixin.qq.com/cgi-bin/webhook/send",
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/upload_media?key=" + testKey, "https://a:b@qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + testKey,
		"http://192.0.2.1/cgi-bin/webhook/send?key=" + testKey, good + "\n" + good} {
		_, err := ParseWebhook(bad)
		if err == nil {
			t.Errorf("accepted %q", bad)
		} else if strings.Contains(err.Error(), testKey) {
			t.Errorf("the refusal shows the key: %s", err)
		}
	}
}
