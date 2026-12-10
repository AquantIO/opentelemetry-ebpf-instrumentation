// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package discover // import "go.opentelemetry.io/obi/pkg/appolly/discover"

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/obi/pkg/ebpf"
	"go.opentelemetry.io/obi/pkg/internal/procs"
)

// libraryRescanDelays are the waits between the reads of a newly instrumented process's memory maps, at
// 1, 3, 8, 18, 38 and 68 seconds after it was instrumented.
//
// OBI finds the shared libraries to probe, libssl among them, in the memory maps it reads when it instruments a
// process. A process that loads a library later, such as a Python application that imports a database driver
// with its own bundled libssl a few seconds into its start, would keep that library unprobed for its whole life.
// The earlier discovery happens in a process's start (a short min_process_age, a short poll_interval), the more
// processes load their libraries after it.
var libraryRescanDelays = []time.Duration{
	time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second,
}

// libraryRescanner attaches the probes of the libraries a process mapped since the last read of its maps.
// *ebpf.ProcessTracer implements it: modules it already probed are skipped.
type libraryRescanner interface {
	NewExecutableInstance(ie *ebpf.Instrumentable) error
}

// rescanLibrariesLater reads the memory maps of a process instrumented by a generic tracer again on
// libraryRescanDelays, in the background, until the process ends or ctx is done.
func (ta *traceAttacher) rescanLibrariesLater(ctx context.Context, tracer *ebpf.ProcessTracer, ie *ebpf.Instrumentable) {
	if tracer == nil || tracer.Type != ebpf.Generic || len(libraryRescanDelays) == 0 {
		return
	}
	go rescanLibraries(ctx, tracer, ie, libraryRescanDelays, ta.log)
}

func rescanLibraries(ctx context.Context, tracer libraryRescanner, ie *ebpf.Instrumentable, delays []time.Duration, log *slog.Logger) {
	pid := ie.FileInfo.Pid()
	for _, delay := range delays {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		// Stop when the process ended, or when its PID now belongs to another process.
		if startTime, err := procs.StartTime(pid); err != nil || startTime != ie.FileInfo.StartTime() {
			return
		}
		if err := tracer.NewExecutableInstance(ie); err != nil {
			log.Debug("stopped reading the memory maps of a process again", "pid", pid, "error", err)
			return
		}
	}
}
