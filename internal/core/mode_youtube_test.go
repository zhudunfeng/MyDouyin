package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"douyin/internal/yt"
)

// fakeYT is the YouTube a test plays against: one video, signed by
// whatever the test pairs or connects. Methods a test does not reach are
// the nil interface's and panic.
type fakeYT struct {
	yt.Service
	ws *yt.WatchSession
}

func (f *fakeYT) HasSession() bool                                        { return false }
func (f *fakeYT) MediaHeaders() map[string]string                         { return map[string]string{} }
func (f *fakeYT) MediaClient() *http.Client                               { return http.DefaultClient }
func (f *fakeYT) SetSigning(string, int)                                  {}
func (f *fakeYT) Watch(context.Context, string) (*yt.WatchSession, error) { return f.ws, nil }
func (f *fakeYT) FetchText(context.Context, string) (string, error) {
	// A player in the shape ytFindPlayerSigner reads.
	return "var _yt_player={};(function(g){var window=this;\nSg=function(a,b,c){a=new g.Q(a,!0);a.set(\"alr\",\"yes\");return a};})(_yt_player);", nil
}
func (f *fakeYT) WaaGenerateIT(_ context.Context, bg, _ string) (string, int, error) {
	if bg != "bg-snapshot" {
		return "", 0, errors.New("unexpected snapshot " + bg)
	}
	return "integrity", 43200, nil
}

func fakeWatch() *yt.WatchSession {
	return &yt.WatchSession{
		VideoID:         "dQw4w9WgXcQ",
		Detail:          yt.VideoDetail{Video: yt.Video{ID: "dQw4w9WgXcQ", Title: "t", DurationSec: 10}},
		ServerABRURL:    "https://rr1.googlevideo.com/videoplayback?n=ORIG&x=1",
		UstreamerConfig: []byte{1},
		PlayerJSURL:     "https://www.youtube.com/s/player/abc/player_es6.vflset/en_US/base.js",
		BgChallenge:     &yt.BotGuardChallenge{Program: "p", GlobalName: "bgvm", InterpreterJS: "/*vm*/"},
		Formats: []yt.Format{
			{Itag: 137, IsVideo: true, MimeType: "video/mp4", Codecs: "avc1.640028", Width: 1920, Height: 1080, Bitrate: 4000000},
			{Itag: 140, IsAudio: true, MimeType: "audio/mp4", Codecs: "mp4a.40.2", Bitrate: 128000},
		},
	}
}

// startYTCore starts a core whose YouTube is fake.
func startYTCore(t *testing.T) *Core {
	t.Helper()
	old := newYTService
	newYTService = func(yt.Config) yt.Service { return &fakeYT{ws: fakeWatch()} }
	t.Cleanup(func() { newYTService = old })
	c, err := Start(t.TempDir(), t.TempDir(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	return c
}

type errorEnvelope struct {
	Error Error `json:"error"`
}

func postPlay(t *testing.T, c *Core, id string) (int, errorEnvelope) {
	t.Helper()
	body, _ := json.Marshal(PlayRequest{Source: ModeYouTube, ID: id})
	req, _ := http.NewRequest(http.MethodPost, c.Info().APIBaseURL+"/api/v1/play", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+c.Info().Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var env errorEnvelope
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return resp.StatusCode, env
}

// fakeCompanion is a paired desktop whose YouTube signer fails as told.
type fakeCompanion struct {
	mu   sync.Mutex
	asks []YTPrepare
}

func (f *fakeCompanion) Online() bool { return true }
func (f *fakeCompanion) WebEval(context.Context, string, string, string, string) (WebResult, error) {
	return WebResult{}, errors.New("not here")
}
func (f *fakeCompanion) YTPrepare(_ context.Context, req YTPrepare) (YTPrepared, error) {
	f.mu.Lock()
	f.asks = append(f.asks, req)
	f.mu.Unlock()
	return YTPrepared{}, errors.New("desktop signer says no")
}

func TestYouTubePlaySignsThroughPairedCompanion(t *testing.T) {
	c := startYTCore(t)
	comp := &fakeCompanion{}
	c.env.setOffload(comp)

	status, env := postPlay(t, c, "dQw4w9WgXcQ")

	comp.mu.Lock()
	asks := append([]YTPrepare(nil), comp.asks...)
	comp.mu.Unlock()
	want := YTPrepare{VideoID: "dQw4w9WgXcQ", ServerABRURL: fakeWatch().ServerABRURL, PlayerJSURL: fakeWatch().PlayerJSURL}
	if len(asks) != 1 || asks[0] != want {
		t.Fatalf("companion asked %+v, want one %+v", asks, want)
	}
	// With no WebView to fall back on, the companion's own failure is the answer.
	if status != http.StatusBadGateway || !strings.Contains(env.Error.Message, "desktop signer says no") {
		t.Fatalf("got %d %+v", status, env)
	}
}

func TestYouTubePlayWithoutSignerAsksForCompanion(t *testing.T) {
	c := startYTCore(t)

	status, env := postPlay(t, c, "dQw4w9WgXcQ")

	if status != http.StatusServiceUnavailable || env.Error.Code != "need_companion" || env.Error.Action != ActionCompanion {
		t.Fatalf("got %d %+v", status, env)
	}
	if !strings.Contains(env.Error.Message, "客厅伴侣") {
		t.Fatalf("message gives no way out: %q", env.Error.Message)
	}
}

// TestYouTubeSignsInTVWebView runs the signer against an app on the native
// bridge that answers each script as the YouTube page would.
func TestYouTubeSignsInTVWebView(t *testing.T) {
	c := startYTCore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u := strings.Replace(c.Info().APIBaseURL, "http://", "ws://", 1) + "/api/v1/native/bridge?token=" + url.QueryEscape(c.Info().Token)
	conn, _, err := websocket.Dial(ctx, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	var mu sync.Mutex
	var steps []string
	go func() {
		for {
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
				Params struct {
					URL   string `json:"url"`
					JS    string `json:"js"`
					Blank bool   `json:"blank"`
				} `json:"params"`
			}
			if wsjson.Read(ctx, conn, &req) != nil {
				return
			}
			step, value := "?", any(map[string]any{"ok": false, "err": "unknown script"})
			for _, s := range []struct {
				mark  string
				value any
			}{
				{"yt-sign:load", map[string]any{"ok": true}},
				{"yt-sign:snap", map[string]any{"ok": true, "bgResp": "bg-snapshot", "ua": "TV"}},
				{"yt-sign:minter", map[string]any{"ok": true}},
				{"yt-sign:mint", map[string]any{"ok": true, "n": "SOLVED", "tok": "AQID"}},
			} {
				if strings.Contains(req.Params.JS, "// "+s.mark+"\n") {
					step, value = s.mark, s.value
				}
			}
			// blank: the WebView does not fetch the page, which it would without
			// the proxy the core uses (#142).
			if req.Method != "webview.eval" || req.Params.URL != ytSignPage || !req.Params.Blank {
				step = fmt.Sprintf("bad %s %s blank=%t", req.Method, req.Params.URL, req.Params.Blank)
			}
			mu.Lock()
			steps = append(steps, step)
			mu.Unlock()
			_ = wsjson.Write(ctx, conn, map[string]any{"id": req.ID, "result": map[string]any{"value": value}, "error": ""})
		}
	}()
	for !c.env.bridge.Connected() {
		if ctx.Err() != nil {
			t.Fatal("bridge never connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
	a, err := c.mode(ModeYouTube)
	if err != nil {
		t.Fatal(err)
	}

	solved, po, err := a.(*ytMode).sign.prepare(ctx, fakeWatch())

	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(solved)
	if q.Query().Get("n") != "SOLVED" || q.Query().Get("x") != "1" || !bytes.Equal(po, []byte{1, 2, 3}) {
		t.Fatalf("signed %q, poToken %v", solved, po)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(steps, ","); got != "yt-sign:load,yt-sign:snap,yt-sign:minter,yt-sign:mint" {
		t.Fatalf("page ran %s", got)
	}
}
