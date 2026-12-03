package connect

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"project-yume/internal/model"
)

func TestCallAPIPreservesReceivedRejectionWhenConnectionCloses(t *testing.T) {
	// Hold the writer so the failure receipt and connection closure are both
	// ready before CallAPI can start waiting for either of them.
	for attempt := 0; attempt < 32; attempt++ {
		conn := &websocket.Conn{}
		writer := newOutboundWriter()
		outboundWriters.Store(conn, writer)
		type apiResult struct {
			response model.APIResponse
			err      error
		}
		result := make(chan apiResult, 1)
		go func() {
			response, err := CallAPIContext(context.Background(), conn, "send_private_msg", nil)
			result <- apiResult{response: response, err: err}
		}()
		var queued queuedMessage
		select {
		case queued = <-writer.queue:
		case <-time.After(time.Second):
			outboundWriters.Delete(conn)
			t.Fatal("API request was not queued")
		}
		var request model.Message
		if err := json.Unmarshal(queued.payload, &request); err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(model.APIResponse{Echo: request.Echo, Status: "failed", RetCode: 100})
		if err != nil {
			t.Fatal(err)
		}
		if !DispatchAPIResponse(payload) {
			t.Fatal("failure receipt was not dispatched")
		}
		writeErr := queued.write(func() error { return nil })
		writer.stop()
		queued.result <- writeErr
		select {
		case got := <-result:
			outboundWriters.Delete(conn)
			if got.err == nil || got.response.Status != "failed" || got.response.RetCode != 100 {
				t.Fatalf("received rejection was lost on disconnect: response=%+v err=%v", got.response, got.err)
			}
		case <-time.After(time.Second):
			outboundWriters.Delete(conn)
			t.Fatal("API request did not finish on disconnect")
		}
	}
}
