package factorycli

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudboss/unobin/pkg/runtime"
)

const maxPlanBoardEntries = 10

type planRunKey struct {
	op      runtime.PlanOp
	address string
}

type runningPlanOp struct {
	op           runtime.PlanOp
	address      string
	start        time.Time
	nextBeat     time.Duration
	beatInterval time.Duration
}

type planBoardEntry struct {
	op      runtime.PlanOp
	address string
	elapsed time.Duration
}

type planRenderer struct {
	out         io.Writer
	label       string
	showSummary bool
	tty         bool
	now         func() time.Time
	started     time.Time
	running     map[planRunKey]*runningPlanOp
	refreshed   int
	readData    int
	failed      int
	boardLines  int
}

func newPlanRenderer(
	out io.Writer,
	label string,
	showSummary bool,
) *planRenderer {
	return &planRenderer{
		out:         out,
		label:       label,
		showSummary: showSummary,
		tty:         isTerminal(out),
		now:         time.Now,
		running:     map[planRunKey]*runningPlanOp{},
	}
}

func startPlanProgress(
	out io.Writer,
	label string,
	showSummary bool,
) (chan<- runtime.PlanEvent, func()) {
	events := make(chan runtime.PlanEvent, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumePlanEvents(events, out, label, showSummary)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(events)
			<-done
		})
	}
	return events, stop
}

func consumePlanEvents(
	events <-chan runtime.PlanEvent,
	out io.Writer,
	label string,
	showSummary bool,
) {
	newPlanRenderer(out, label, showSummary).run(events)
}

func (r *planRenderer) run(events <-chan runtime.PlanEvent) {
	if r.started.IsZero() {
		r.started = r.now()
	}
	if r.tty {
		r.drawBoard()
	}
	ticker := time.NewTicker(liveRefresh)
	defer ticker.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				r.finish()
				return
			}
			r.handleEvent(ev)
		case <-ticker.C:
			r.tick()
		}
	}
}

func (r *planRenderer) finish() {
	if !r.tty {
		return
	}
	r.clearBoard()
	if !r.showSummary || r.failed > 0 {
		return
	}
	summary := formatPlanProgressSummary(r.refreshed, r.readData, r.now().Sub(r.started))
	if summary != "" {
		fmt.Fprintln(r.out, summary)
	}
}

func (r *planRenderer) handleEvent(ev runtime.PlanEvent) {
	key := planRunKey{op: ev.Op, address: ev.Address}
	switch ev.Stage {
	case runtime.StageStart:
		start := ev.Time
		if start.IsZero() {
			start = r.now()
		}
		r.running[key] = &runningPlanOp{
			op:           ev.Op,
			address:      ev.Address,
			start:        start,
			nextBeat:     firstBeat,
			beatInterval: firstBeat,
		}
	case runtime.StageDone:
		delete(r.running, key)
		switch ev.Op {
		case runtime.PlanOpRefresh:
			r.refreshed++
		case runtime.PlanOpRead:
			r.readData++
		}
	case runtime.StageFail:
		delete(r.running, key)
		r.failed++
	}
	if r.tty {
		r.refresh()
	}
}

func (r *planRenderer) tick() {
	if r.tty {
		r.refresh()
		return
	}
	r.heartbeat()
}

func (r *planRenderer) heartbeat() {
	now := r.now()
	keys := make([]planRunKey, 0, len(r.running))
	for k := range r.running {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b planRunKey) int {
		if c := cmp.Compare(a.address, b.address); c != 0 {
			return c
		}
		return cmp.Compare(a.op, b.op)
	})
	for _, k := range keys {
		s := r.running[k]
		elapsed := now.Sub(s.start)
		if elapsed < s.nextBeat {
			continue
		}
		fmt.Fprintf(r.out, "[%s] still %s (%s)\n",
			now.Format("15:04:05"), formatPlanOpTarget(s.op, s.address), formatDuration(elapsed))
		for s.nextBeat <= elapsed {
			if s.beatInterval <= 0 {
				s.beatInterval = firstBeat
			}
			s.nextBeat += s.beatInterval
			s.beatInterval *= 2
			if s.beatInterval > maxBeatInterval {
				s.beatInterval = maxBeatInterval
			}
		}
	}
}

func (r *planRenderer) refresh() {
	r.clearBoard()
	r.drawBoard()
}

func (r *planRenderer) drawBoard() {
	lines := renderPlanBoard(r.label, r.refreshed+r.readData, r.boardEntries())
	for _, line := range lines {
		fmt.Fprintln(r.out, line)
	}
	r.boardLines = len(lines)
}

func (r *planRenderer) clearBoard() {
	if r.boardLines == 0 {
		return
	}
	fmt.Fprintf(r.out, "\x1b[%dA\x1b[J", r.boardLines)
	r.boardLines = 0
}

func (r *planRenderer) boardEntries() []planBoardEntry {
	now := r.now()
	entries := make([]planBoardEntry, 0, len(r.running))
	for _, s := range r.running {
		entries = append(entries, planBoardEntry{
			op:      s.op,
			address: s.address,
			elapsed: now.Sub(s.start),
		})
	}
	return entries
}

func renderPlanBoard(label string, done int, running []planBoardEntry) []string {
	header := formatPlanBoardHeader(label, done, len(running))
	if len(running) == 0 {
		return []string{header}
	}
	sorted := slices.Clone(running)
	slices.SortFunc(sorted, func(a, b planBoardEntry) int {
		if c := cmp.Compare(a.address, b.address); c != 0 {
			return c
		}
		return cmp.Compare(a.op, b.op)
	})
	shown := min(len(sorted), maxPlanBoardEntries)
	lines := make([]string, 0, shown+2)
	lines = append(lines, header)
	for _, e := range sorted[:shown] {
		lines = append(lines, fmt.Sprintf("  %s (%s)",
			formatPlanOpTarget(e.op, e.address), formatDuration(e.elapsed)))
	}
	if extra := len(sorted) - shown; extra > 0 {
		lines = append(lines, fmt.Sprintf("  ... and %d more", extra))
	}
	return lines
}

func formatPlanBoardHeader(label string, done, inFlight int) string {
	switch {
	case done > 0 && inFlight > 0:
		return fmt.Sprintf("%s... (%d done, %d in flight)", label, done, inFlight)
	case done > 0:
		return fmt.Sprintf("%s... (%d done)", label, done)
	case inFlight > 0:
		return fmt.Sprintf("%s... (%d in flight)", label, inFlight)
	default:
		return label + "..."
	}
}

func formatPlanOpTarget(op runtime.PlanOp, address string) string {
	switch op {
	case runtime.PlanOpLoadState:
		return "loading state"
	case runtime.PlanOpRefresh:
		if address == "" {
			return "refreshing"
		}
		return "refreshing " + address
	case runtime.PlanOpRead:
		if address == "" {
			return "reading"
		}
		return "reading " + address
	default:
		if address == "" {
			return string(op)
		}
		return string(op) + " " + address
	}
}

func formatPlanProgressSummary(refreshed, readData int, elapsed time.Duration) string {
	parts := make([]string, 0, 2)
	if refreshed > 0 {
		parts = append(parts, fmt.Sprintf("refreshed %d %s",
			refreshed, pluralize(refreshed, "resource", "resources")))
	}
	if readData > 0 {
		parts = append(parts, fmt.Sprintf("read %d %s",
			readData, pluralize(readData, "data source", "data sources")))
	}
	if len(parts) == 0 {
		return ""
	}
	text := strings.Join(parts, ", ")
	text = strings.ToUpper(text[:1]) + text[1:]
	return fmt.Sprintf("%s (%s)", text, formatDuration(elapsed))
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
