package client

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPodLogOptionsUnboundedByDefault(t *testing.T) {
	opts := podLogOptions("c", false)
	assert.Nil(t, opts.LimitBytes)
	assert.Nil(t, opts.TailLines)
	assert.Equal(t, "c", opts.Container)
	assert.True(t, opts.Timestamps)
	assert.False(t, opts.Previous)
	assert.True(t, podLogOptions("c", true).Previous)
}

func TestPodLogOptionsCapped(t *testing.T) {
	oldLimit, oldTail := PodLogLimitBytes, PodLogTailLines
	t.Cleanup(func() { PodLogLimitBytes, PodLogTailLines = oldLimit, oldTail })
	PodLogLimitBytes, PodLogTailLines = 1000, 10

	opts := podLogOptions("c", true)
	require.NotNil(t, opts.LimitBytes)
	assert.Equal(t, int64(1000), *opts.LimitBytes)
	// the newest lines are requested, so a capped log keeps recent data
	require.NotNil(t, opts.TailLines)
	assert.Equal(t, int64(10), *opts.TailLines)
	assert.True(t, opts.Previous)
}
