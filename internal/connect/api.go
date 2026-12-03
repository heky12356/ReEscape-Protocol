package connect

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"project-yume/internal/model"
	"project-yume/internal/utils"

	"github.com/gorilla/websocket"
)

const apiCallTimeout = 5 * time.Second

var (
	apiResponseWaiters sync.Map // map[string]chan model.APIResponse
)

type APIWriteOptions struct {
	Guard     func(func() error) error
	OnWritten func()
}

func CallAPI(conn *websocket.Conn, action string, params interface{}) (model.APIResponse, error) {
	return CallAPIContext(context.Background(), conn, action, params)
}

func CallAPIContext(ctx context.Context, conn *websocket.Conn, action string, params interface{}, options ...APIWriteOptions) (model.APIResponse, error) {
	if conn == nil {
		return model.APIResponse{}, fmt.Errorf("websocket connection is nil")
	}

	echo := utils.NewRequestID("api")
	waiter := make(chan model.APIResponse, 1)
	apiResponseWaiters.Store(echo, waiter)
	defer apiResponseWaiters.Delete(echo)

	request := model.Message{
		Action: action,
		Params: params,
		Echo:   echo,
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return model.APIResponse{}, err
	}

	var option APIWriteOptions
	if len(options) > 0 {
		option = options[0]
	}
	guard := func(write func() error) error {
		commit := func() error {
			if err := write(); err != nil {
				return err
			}
			if option.OnWritten != nil {
				option.OnWritten()
			}
			return nil
		}
		if option.Guard != nil {
			return option.Guard(commit)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return commit()
	}
	if err := WriteMessageContext(ctx, conn, websocket.TextMessage, payload, guard); err != nil {
		return model.APIResponse{}, err
	}
	// The request has crossed the send boundary. Cancellation may stop later
	// segments, but must not erase this write while its receipt is pending.

	timer := time.NewTimer(apiCallTimeout)
	defer timer.Stop()

	var resp model.APIResponse
	var waitErr error
	select {
	case resp = <-waiter:
	case <-timer.C:
		waitErr = fmt.Errorf("onebot api %s timeout", action)
	case <-ConnectionDone(conn):
		waitErr = fmt.Errorf("onebot api %s connection closed", action)
	}
	if waitErr != nil {
		// A receipt already dispatched before disconnect/timeout takes
		// precedence, especially an explicit rejection of a written message.
		select {
		case resp = <-waiter:
		default:
			return model.APIResponse{}, waitErr
		}
	}
	if resp.Status != "" && resp.Status != "ok" {
		return resp, fmt.Errorf("onebot api %s failed: status=%s retcode=%d", action, resp.Status, resp.RetCode)
	}
	if resp.RetCode != 0 {
		return resp, fmt.Errorf("onebot api %s failed: retcode=%d", action, resp.RetCode)
	}
	return resp, nil
}

func DispatchAPIResponse(raw []byte) bool {
	var resp model.APIResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return false
	}
	if resp.Echo == "" {
		return false
	}

	waiterValue, ok := apiResponseWaiters.Load(resp.Echo)
	if !ok {
		return false
	}

	waiter := waiterValue.(chan model.APIResponse)
	select {
	case waiter <- resp:
	default:
	}
	return true
}
