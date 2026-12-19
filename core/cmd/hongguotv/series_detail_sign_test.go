package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func assertDetailV5Request(t *testing.T, r *http.Request, body []byte) {
	t.Helper()
	stamp, err := strconv.ParseUint(r.Header.Get("X-Khronos"), 10, 32)
	if err != nil {
		t.Fatal("metadata timestamp missing")
	}
	branch, _, digest := passportBranch(r.URL.RawQuery, body, uint32(stamp))
	if branch&15 != 12 || r.Header.Get("X-Helios") == "" || r.Header.Get("X-Gorgon") != "" {
		t.Error("metadata did not use the V5 profile")
	}
	if r.Header.Get("X-SS-STUB") != strings.ToUpper(hex.EncodeToString(digest[:])) {
		t.Error("signature lost the exact transmitted body")
	}
	medusa, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Medusa"))
	if err != nil || len(medusa) < 4 || binary.LittleEndian.Uint32(medusa[:4])^uint32(stamp) != 5 {
		t.Error("metadata Medusa version is not V5")
	}
	parts := strings.Split(r.URL.RawQuery, "&")
	if !strings.HasPrefix(parts[len(parts)-1], "_rticket=") || !sort.StringsAreSorted(parts[:len(parts)-1]) {
		t.Error("metadata query order changed")
	}
}

func TestSeriesDetailV5EndpointIsolation(t *testing.T) {
	body := []byte(`{"series_id":"9000000000000000001","biz_param":{"source":7}}`)
	for _, tc := range []struct {
		name, method, path string
		v5                 bool
	}{
		// Both live directory routes keep the ordinary Passport signature:
		// the V5 playback profile makes upstream answer with an empty body.
		{"directory-stats-metadata", "POST", seriesDetailAppPath, false},
		{"single-directory", "POST", seriesDetailSinglePath, false},
		{"login", "POST", "/passport/mobile/sms_login/", false},
		{"favorite-write", "POST", "/reading/bookapi/bookshelf/video/update/v", false},
		{"like-write", "POST", "/novel/articleapi/do_action/v1/", false},
		{"comment-read", "GET", "/novel/commentapi/comment/list/123/v1/", false},
		{"album-directory", "POST", "/novel/player/album_detail/v1/", false},
		{"playback-model", "POST", "/novel/player/multi_video_model/player/v1", false},
		{"different-method", "GET", seriesDetailAppPath, false},
		{"different-path", "POST", seriesDetailAppPath + "/extra", false},
		{"single-different-method", "GET", seriesDetailSinglePath, false},
		{"single-different-path", "POST", seriesDetailSinglePath + "extra", false},
		{"single-missing-slash", "POST", strings.TrimSuffix(seriesDetailSinglePath, "/"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				actual, _ := io.ReadAll(r.Body)
				if !bytes.Equal(actual, body) || r.Method != tc.method || r.URL.Path != tc.path {
					t.Error("request method/path/body changed")
				}
				q := r.URL.Query()
				if q.Get("custom") != "中文 / +&" || q.Get("device_id") != "123" || q.Get("iid") != "456" || q.Get("version_code") != "74932" {
					t.Error("existing parameters or identity changed")
				}
				cookie, _ := r.Cookie("sessionid")
				if cookie == nil || cookie.Value != "synthetic" || r.Header.Get("X-Tt-Token") != "synthetic-token" {
					t.Error("existing account attachment lost")
				}
				if tc.v5 {
					assertDetailV5Request(t, r, actual)
				} else if r.Header.Get("X-Gorgon") == "" || r.Header.Get("X-Medusa") == "" {
					t.Error("unrelated Passport profile changed")
				}
				ioJSON(w, `{"code":0,"data":{"id":9000000000000000014}}`)
			}))
			defer upstream.Close()
			c := newPassportClient(accountSession{DeviceID: "123", InstallID: "456", Cookies: map[string]string{"sessionid": "synthetic"}, Token: "synthetic-token"})
			c.base = upstream.URL
			q := url.Values{"custom": {"中文 / +&"}}
			result, err := c.cloudJSONBody(context.Background(), tc.path, tc.method, q, body, "application/json; charset=utf-8", nil)
			if err != nil || calls != 1 || !reflect.DeepEqual(q, url.Values{"custom": {"中文 / +&"}}) {
				t.Fatalf("request failed, retried or mutated input: %v calls=%d", err, calls)
			}
			data, _ := asMap(result["data"])
			if asString(data["id"]) != "9000000000000000014" {
				t.Error("metadata number precision lost")
			}
		})
	}
}

// The public directory routes must never be diverted into the V5 playback
// profile: upstream answers every one of them with an HTTP 200 empty body
// under that envelope, which the player sees as an unavailable episode.
func TestSeriesDirectoryRoutesNeverUseTheV5Profile(t *testing.T) {
	for _, route := range seriesDirectoryRoutes() {
		t.Run(route.name, func(t *testing.T) {
			c := newPassportClient(accountSession{DeviceID: "123", InstallID: "456"})
			c.http.Transport = miniReelTestRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("X-Gorgon") == "" {
					t.Errorf("route %s lost the Passport signature", route.path)
				}
				stamp, err := strconv.ParseUint(r.Header.Get("X-Khronos"), 10, 32)
				if err != nil {
					t.Fatal("timestamp missing")
				}
				branch, _, _ := passportBranch(r.URL.RawQuery, nil, uint32(stamp))
				if branch&15 == 12 {
					t.Errorf("route %s used the V5 branch", route.path)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{}}`))}, nil
			})
			_, _ = c.cloudJSON(context.Background(), route.path, http.MethodPost, nil, map[string]any{"series_id": "9000000000000000001"})
		})
	}
}

func TestSeriesDetailV5KeepsErrorsAndCancellation(t *testing.T) {
	for _, tc := range []struct{ name, response string }{
		{"empty", ""}, {"business", `{"code":403,"data":{}}`}, {"malformed", `{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newPassportClient(accountSession{DeviceID: "123", InstallID: "456"})
			c.http.Transport = miniReelTestRoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.response))}, nil
			})
			_, err := c.cloudJSON(context.Background(), seriesDetailAppPath, "POST", nil, map[string]any{"series_id": "123"})
			if err == nil || calls != 1 || tc.name == "empty" && !errors.Is(err, errPassportEmptyResponse) {
				t.Errorf("failure was lost or retried: %v calls=%d", err, calls)
			}
		})
	}
	c := newPassportClient(accountSession{DeviceID: "123", InstallID: "456"})
	c.http.Transport = miniReelTestRoundTripper(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.cloudJSON(ctx, seriesDetailAppPath, "POST", nil, map[string]any{"series_id": "123"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}
