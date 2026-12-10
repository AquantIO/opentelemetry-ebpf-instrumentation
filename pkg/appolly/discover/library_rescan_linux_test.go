// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package discover

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/obi/pkg/appolly/app"
	"go.opentelemetry.io/obi/pkg/appolly/app/svc"
	execpkg "go.opentelemetry.io/obi/pkg/appolly/discover/exec"
	"go.opentelemetry.io/obi/pkg/ebpf"
	"go.opentelemetry.io/obi/pkg/internal/procs"
)

type countingRescanner struct {
	calls atomic.Int32
	err   error
}

func (c *countingRescanner) NewExecutableInstance(_ *ebpf.Instrumentable) error {
	c.calls.Add(1)
	return c.err
}

func rescanInstrumentable(t *testing.T, pid app.PID, startTime uint64) *ebpf.Instrumentable {
	t.Helper()
	return &ebpf.Instrumentable{FileInfo: execpkg.New(execpkg.Init{
		Service:   svc.Attrs{UID: svc.UID{Name: "svc", Namespace: "ns"}},
		Pid:       pid,
		StartTime: startTime,
	})}
}

func TestRescanLibraries(t *testing.T) {
	delays := []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	pid := app.PID(os.Getpid())
	startTime, err := procs.StartTime(pid)
	require.NoError(t, err)

	t.Run("reads the maps of a running process on every delay", func(t *testing.T) {
		tracer := &countingRescanner{}

		rescanLibraries(t.Context(), tracer, rescanInstrumentable(t, pid, startTime), delays, slog.Default())

		assert.Equal(t, int32(len(delays)), tracer.calls.Load())
	})

	t.Run("stops when the PID belongs to another process", func(t *testing.T) {
		tracer := &countingRescanner{}

		rescanLibraries(t.Context(), tracer, rescanInstrumentable(t, pid, startTime+1), delays, slog.Default())

		assert.Zero(t, tracer.calls.Load())
	})

	t.Run("stops when the process ended", func(t *testing.T) {
		tracer := &countingRescanner{}

		rescanLibraries(t.Context(), tracer, rescanInstrumentable(t, exitedProcessPID(t), startTime), delays, slog.Default())

		assert.Zero(t, tracer.calls.Load())
	})

	t.Run("stops after a failed attach", func(t *testing.T) {
		tracer := &countingRescanner{err: errors.New("tracer stopped")}

		rescanLibraries(t.Context(), tracer, rescanInstrumentable(t, pid, startTime), delays, slog.Default())

		assert.Equal(t, int32(1), tracer.calls.Load())
	})

	t.Run("stops when the context is done", func(t *testing.T) {
		tracer := &countingRescanner{}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		rescanLibraries(ctx, tracer, rescanInstrumentable(t, pid, startTime), []time.Duration{time.Hour}, slog.Default())

		assert.Zero(t, tracer.calls.Load())
	})
}
