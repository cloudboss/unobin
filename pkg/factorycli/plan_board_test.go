package factorycli

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/runtime"
)

func TestRenderPlanBoard(t *testing.T) {
	many := make([]planBoardEntry, 12)
	for i := range many {
		many[i] = planBoardEntry{
			op:      runtime.PlanOpRefresh,
			address: fmt.Sprintf("resource.item[%02d]", i),
			elapsed: time.Second,
		}
	}

	tests := []struct {
		name    string
		label   string
		done    int
		running []planBoardEntry
		want    []string
	}{
		{
			name:  "idle header",
			label: "Planning",
			want:  []string{"Planning..."},
		},
		{
			name:  "loading state",
			label: "Planning",
			running: []planBoardEntry{
				{op: runtime.PlanOpLoadState, elapsed: 200 * time.Millisecond},
			},
			want: []string{
				"Planning... (1 in flight)",
				"  loading state (200ms)",
			},
		},
		{
			name:  "done and in flight sorted by address",
			label: "Planning",
			done:  5,
			running: []planBoardEntry{
				{
					op:      runtime.PlanOpRefresh,
					address: "resource.b",
					elapsed: 2 * time.Second,
				},
				{
					op:      runtime.PlanOpRead,
					address: "data-source.a",
					elapsed: 500 * time.Millisecond,
				},
			},
			want: []string{
				"Planning... (5 done, 2 in flight)",
				"  reading data-source.a (500ms)",
				"  refreshing resource.b (2.0s)",
			},
		},
		{
			name:  "done only",
			label: "Refreshing",
			done:  3,
			want:  []string{"Refreshing... (3 done)"},
		},
		{
			name:    "caps displayed entries at ten",
			label:   "Planning",
			done:    1,
			running: many,
			want: []string{
				"Planning... (1 done, 12 in flight)",
				"  refreshing resource.item[00] (1.0s)",
				"  refreshing resource.item[01] (1.0s)",
				"  refreshing resource.item[02] (1.0s)",
				"  refreshing resource.item[03] (1.0s)",
				"  refreshing resource.item[04] (1.0s)",
				"  refreshing resource.item[05] (1.0s)",
				"  refreshing resource.item[06] (1.0s)",
				"  refreshing resource.item[07] (1.0s)",
				"  refreshing resource.item[08] (1.0s)",
				"  refreshing resource.item[09] (1.0s)",
				"  ... and 2 more",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, renderPlanBoard(tt.label, tt.done, tt.running))
		})
	}
}

func TestFormatPlanProgressSummary(t *testing.T) {
	tests := []struct {
		name      string
		refreshed int
		readData  int
		elapsed   time.Duration
		want      string
	}{
		{name: "nothing", elapsed: time.Second, want: ""},
		{
			name:      "single resource",
			refreshed: 1,
			elapsed:   250 * time.Millisecond,
			want:      "Refreshed 1 resource (250ms)",
		},
		{
			name:      "multiple resources",
			refreshed: 4,
			elapsed:   1500 * time.Millisecond,
			want:      "Refreshed 4 resources (1.5s)",
		},
		{
			name:     "single data source",
			readData: 1,
			elapsed:  400 * time.Millisecond,
			want:     "Read 1 data source (400ms)",
		},
		{
			name:      "both resources and data sources",
			refreshed: 3,
			readData:  2,
			elapsed:   2200 * time.Millisecond,
			want:      "Refreshed 3 resources, read 2 data sources (2.2s)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, formatPlanProgressSummary(tt.refreshed, tt.readData, tt.elapsed))
		})
	}
}

func TestPlanRendererTTYLifecycleAndSummary(t *testing.T) {
	buf := &bytes.Buffer{}
	now := time.Unix(3000, 0)
	r := &planRenderer{
		out:         buf,
		label:       "Planning",
		showSummary: true,
		tty:         true,
		now:         func() time.Time { return now },
		started:     now,
		running:     map[planRunKey]*runningPlanOp{},
	}

	events := make(chan runtime.PlanEvent, 8)
	events <- runtime.PlanEvent{
		Op: runtime.PlanOpLoadState, Stage: runtime.StageStart, Time: now,
	}
	events <- runtime.PlanEvent{
		Op: runtime.PlanOpLoadState, Stage: runtime.StageDone, Time: now,
	}
	events <- runtime.PlanEvent{
		Address: "resource.a", Kind: runtime.NodeResource,
		Op: runtime.PlanOpRefresh, Stage: runtime.StageStart, Time: now,
	}
	events <- runtime.PlanEvent{
		Address: "data-source.b", Kind: runtime.NodeDataSource,
		Op: runtime.PlanOpRead, Stage: runtime.StageStart, Time: now,
	}
	now = now.Add(1500 * time.Millisecond)
	events <- runtime.PlanEvent{
		Address: "resource.a", Kind: runtime.NodeResource,
		Op: runtime.PlanOpRefresh, Stage: runtime.StageDone, Time: now,
	}
	events <- runtime.PlanEvent{
		Address: "data-source.b", Kind: runtime.NodeDataSource,
		Op: runtime.PlanOpRead, Stage: runtime.StageDone, Time: now,
	}
	close(events)

	r.run(events)
	out := buf.String()
	assert.Contains(t, out, "Planning...")
	assert.Contains(t, out, "refreshing resource.a")
	assert.Contains(t, out, "reading data-source.b")
	assert.Contains(t, out, "\x1b[")
	assert.True(
		t,
		bytes.HasSuffix(
			buf.Bytes(),
			[]byte("\x1b[1A\x1b[JRefreshed 1 resource, read 1 data source (1.5s)\n"),
		),
		"board should clear right before the summary line; got %q", out,
	)
}

func TestPlanRendererTTYOmitsSummaryOnFailureOrDisabled(t *testing.T) {
	now := time.Unix(3000, 0)

	t.Run("failure suppresses summary", func(t *testing.T) {
		buf := &bytes.Buffer{}
		r := &planRenderer{
			out:         buf,
			label:       "Planning",
			showSummary: true,
			tty:         true,
			now:         func() time.Time { return now },
			started:     now,
			running:     map[planRunKey]*runningPlanOp{},
		}
		events := make(chan runtime.PlanEvent, 4)
		events <- runtime.PlanEvent{
			Address: "resource.a", Kind: runtime.NodeResource,
			Op: runtime.PlanOpRefresh, Stage: runtime.StageStart, Time: now,
		}
		events <- runtime.PlanEvent{
			Address: "resource.a", Kind: runtime.NodeResource,
			Op: runtime.PlanOpRefresh, Stage: runtime.StageDone, Time: now,
		}
		events <- runtime.PlanEvent{
			Address: "resource.b", Kind: runtime.NodeResource,
			Op: runtime.PlanOpRefresh, Stage: runtime.StageStart, Time: now,
		}
		events <- runtime.PlanEvent{
			Address: "resource.b", Kind: runtime.NodeResource,
			Op: runtime.PlanOpRefresh, Stage: runtime.StageFail, Time: now,
			Err: errors.New("boom"),
		}
		close(events)
		r.run(events)
		assert.NotContains(t, buf.String(), "Refreshed ")
	})

	t.Run("refresh command suppresses duplicate summary", func(t *testing.T) {
		buf := &bytes.Buffer{}
		r := &planRenderer{
			out:         buf,
			label:       "Refreshing",
			showSummary: false,
			tty:         true,
			now:         func() time.Time { return now },
			started:     now,
			running:     map[planRunKey]*runningPlanOp{},
		}
		events := make(chan runtime.PlanEvent, 2)
		events <- runtime.PlanEvent{
			Address: "resource.a", Kind: runtime.NodeResource,
			Op: runtime.PlanOpRefresh, Stage: runtime.StageStart, Time: now,
		}
		events <- runtime.PlanEvent{
			Address: "resource.a", Kind: runtime.NodeResource,
			Op: runtime.PlanOpRefresh, Stage: runtime.StageDone, Time: now,
		}
		close(events)
		r.run(events)
		assert.NotContains(t, buf.String(), "Refreshed ")
	})
}

func TestPlanRendererNonTTYQuietFastAndHeartbeatsSlow(t *testing.T) {
	buf := &bytes.Buffer{}
	now := time.Unix(1000, 0)
	r := &planRenderer{
		out:         buf,
		label:       "Planning",
		showSummary: true,
		tty:         false,
		now:         func() time.Time { return now },
		started:     now,
		running:     map[planRunKey]*runningPlanOp{},
	}

	r.handleEvent(runtime.PlanEvent{
		Address: "resource.fast", Kind: runtime.NodeResource,
		Op: runtime.PlanOpRefresh, Stage: runtime.StageStart, Time: now,
	})
	r.handleEvent(runtime.PlanEvent{
		Address: "resource.fast", Kind: runtime.NodeResource,
		Op: runtime.PlanOpRefresh, Stage: runtime.StageDone, Time: now.Add(time.Second),
	})
	require.Empty(t, buf.String())

	r.handleEvent(runtime.PlanEvent{
		Address: "resource.slow", Kind: runtime.NodeResource,
		Op: runtime.PlanOpRefresh, Stage: runtime.StageStart, Time: now,
	})
	now = now.Add(9 * time.Second)
	r.heartbeat()
	require.Empty(t, buf.String())

	now = now.Add(1 * time.Second)
	r.heartbeat()
	require.Contains(t, buf.String(), "still refreshing resource.slow (10.0s)")
	require.NotContains(t, buf.String(), "\x1b[")

	buf.Reset()
	now = now.Add(10 * time.Second)
	r.heartbeat()
	require.Contains(t, buf.String(), "still refreshing resource.slow (20.0s)")

	r.handleEvent(runtime.PlanEvent{
		Op: runtime.PlanOpLoadState, Stage: runtime.StageStart, Time: now,
	})
	r.handleEvent(runtime.PlanEvent{
		Address: "data-source.slow", Kind: runtime.NodeDataSource,
		Op: runtime.PlanOpRead, Stage: runtime.StageStart, Time: now,
	})
	buf.Reset()
	now = now.Add(10 * time.Second)
	r.heartbeat()
	assert.Contains(t, buf.String(), "still loading state (10.0s)")
	assert.Contains(t, buf.String(), "still reading data-source.slow (10.0s)")
}

func TestPlanAndRefreshMachineFormatLeavesStderrEmpty(t *testing.T) {
	info, stackPath := setupCommandWorkspace(t)

	_, stderr, err := runFactoryCommand(
		info, "plan", "--allow-version-mismatch", "--format", "json", "-c", stackPath,
	)
	require.NoError(t, err)
	assert.Empty(t, stderr)

	_, stderr, err = runFactoryCommand(
		info, "refresh", "--allow-version-mismatch", "--format", "json", "-c", stackPath,
	)
	require.NoError(t, err)
	assert.Empty(t, stderr)
}
