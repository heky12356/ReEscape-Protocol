package connect

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

func TestCallAPIUsesConfiguredResponseTimeout(t *testing.T) {
	conn := &websocket.Conn{}
	writer := newOutboundWriter()
	outboundWriters.Store(conn, writer)
	t.Cleanup(func() { outboundWriters.Delete(conn) })

	type apiResult struct {
		response model.APIResponse
		err      error
	}
	result := make(chan apiResult, 1)
	go func() {
		response, err := CallAPIContext(
			context.Background(),
			conn,
			"get_forward_msg",
			nil,
			APIWriteOptions{Timeout: 25 * time.Millisecond},
		)
		result <- apiResult{response: response, err: err}
	}()

	var queued queuedMessage
	select {
	case queued = <-writer.queue:
	case <-time.After(time.Second):
		t.Fatal("API request was not queued")
	}
	writeErr := queued.write(func() error { return nil })
	queued.result <- writeErr
	close(queued.result)

	select {
	case got := <-result:
		if got.err == nil || !strings.Contains(got.err.Error(), "timeout") {
			t.Fatalf("configured response timeout was not applied: %v", got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("configured response timeout did not finish the API call")
	}
}

func TestCallAPICanStopWaitingWhenContextIsCancelledAfterWrite(t *testing.T) {
	conn := &websocket.Conn{}
	writer := newOutboundWriter()
	outboundWriters.Store(conn, writer)
	t.Cleanup(func() { outboundWriters.Delete(conn) })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := CallAPIContext(
			ctx,
			conn,
			"get_forward_msg",
			nil,
			APIWriteOptions{Timeout: time.Second, CancelWaitOnContext: true},
		)
		result <- err
	}()

	var queued queuedMessage
	select {
	case queued = <-writer.queue:
	case <-time.After(time.Second):
		t.Fatal("API request was not queued")
	}
	writeErr := queued.write(func() error { return nil })
	queued.result <- writeErr
	close(queued.result)
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("context cancellation was not returned: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled API wait did not stop")
	}
}
