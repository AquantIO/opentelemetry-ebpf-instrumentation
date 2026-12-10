// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package export

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDefaultDurationHistogramCoversSlowOperations(t *testing.T) {
	assert.Equal(t,
		[]float64{0, 0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 15, 30, 60, 120, 300},
		DefaultBuckets.DurationHistogram)
	assert.IsIncreasing(t, DefaultBuckets.DurationHistogram)
}
