package utils

import (
	"sync/atomic"
)

type RuntimeLogSink func(kind, payload string) error
type runtimeLogTarget struct{ sink RuntimeLogSink }

var runtimeLogTargetValue atomic.Pointer[runtimeLogTarget]

func SetRuntimeLogSink(sink RuntimeLogSink) {
	if sink == nil {
		runtimeLogTargetValue.Store(nil)
	} else {
		runtimeLogTargetValue.Store(&runtimeLogTarget{sink})
	}
}
func persistRuntimeLog(kind, payload string) error {
	if target := runtimeLogTargetValue.Load(); target != nil {
		return target.sink(kind, payload)
	}
	return nil
}

type databaseLogWriter struct{}

func (databaseLogWriter) Write(data []byte) (int, error) {
	err := persistRuntimeLog("application", string(data))
	return len(data), err
}
