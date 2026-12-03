package connect

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"project-yume/internal/config"
	"project-yume/internal/model"
)

func TestInitUsesConfiguredEndpointAndBearerToken(t *testing.T) {
	for _, test := range []struct {
		name     string
		path     string
		explicit bool
	}{
		{"llbot universal", "/", true},
		{"custom proxy path", "/qq/onebot", true},
		{"legacy endpoint", "/ws", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.GetConfig()
			previousURL, previousToken := cfg.OneBotWSURL, cfg.Token
			t.Cleanup(func() { cfg.OneBotWSURL, cfg.Token = previousURL, previousToken })
			cfg.Token = "test-access-token"
			upgrader := websocket.Upgrader{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != test.path || r.Header.Get("Authorization") != "Bearer test-access-token" {
					t.Errorf("unexpected handshake: path=%q authorization matches=%v", r.URL.Path, r.Header.Get("Authorization") == "Bearer test-access-token")
					http.Error(w, "bad handshake", http.StatusBadRequest)
					return
				}
				peer, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer peer.Close()
				_ = peer.WriteJSON(map[string]string{"connected": "ok"})
				_, _, _ = peer.ReadMessage()
			}))
			defer server.Close()
			host := strings.TrimPrefix(server.URL, "http://")
			cfg.OneBotWSURL = ""
			if test.explicit {
				cfg.OneBotWSURL = "ws://" + host + test.path
				host = "unused.invalid:1" // The explicit URL must override the legacy host.
			}
			conn, err := Init(host)
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			defer Close(conn)
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			var reply map[string]string
			if err := conn.ReadJSON(&reply); err != nil || reply["connected"] != "ok" {
				t.Fatalf("handshake did not produce usable connection: reply=%v err=%v", reply, err)
			}
		})
	}
}

func TestCallAPIReceivesMatchingResponse(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var request model.Message
		if err := conn.ReadJSON(&request); err != nil {
			t.Error(err)
			return
		}
		response, _ := json.Marshal(model.APIResponse{Status: "ok", Echo: request.Echo})
		if err := conn.WriteMessage(websocket.TextMessage, response); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	dialer := websocket.DefaultDialer
	conn, _, err := dialer.Dial("ws"+server.URL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer Close(conn)
	go func() {
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_ = DispatchAPIResponse(payload)
		}
	}()

	response, err := CallAPI(conn, "get_status", map[string]any{"detail": true})
	if err != nil {
		t.Fatalf("CallAPI: %v", err)
	}
	if response.Status != "ok" {
		t.Fatalf("status = %q, want ok", response.Status)
	}
}

func TestCallAPIFailsWhenConnectionCloses(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			defer conn.Close()
			_, _, _ = conn.ReadMessage()
		}
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+server.URL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := CallAPI(conn, "get_status", nil)
		result <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if err := Close(conn); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("CallAPI returned nil after connection close")
		}
	case <-time.After(time.Second):
		t.Fatal("CallAPI did not fail after connection close")
	}
}
