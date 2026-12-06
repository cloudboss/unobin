package runtime

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"
)

type operationNodeKind string

const (
	opNodeScopeEntry        operationNodeKind = "scope-entry"
	opNodeAcquire           operationNodeKind = "acquire"
	opNodeEvalConfig        operationNodeKind = "eval-config"
	opNodeCRUD              operationNodeKind = "crud"
	opNodeCompositeComplete operationNodeKind = "composite-complete"
)

type operationNodeID struct {
	kind       operationNodeKind
	address    string
	view       string
	generation uint64
}

func (id operationNodeID) String() string {
	return fmt.Sprintf("%s:%s:%s:%d", id.kind, id.address, id.view, id.generation)
}

type operationEdgeKind uint8

const (
	edgeEvalPrereq operationEdgeKind = iota
	edgeManagedDep
	edgeDestroyOrder
)

type operationNode struct {
	id      operationNodeID
	lock    string
	timeout time.Duration
	run     func(context.Context) error
}

type operationEdge struct {
	from operationNodeID
	to   operationNodeID
}

type operationGraph struct {
	order      []operationNodeID
	nodes      map[operationNodeID]*operationNode
	dependents map[operationNodeID][]operationNodeID
	indegree   map[operationNodeID]int
	edges      map[operationEdge]operationEdgeKind
}

type operationRunOptions struct {
	parallelism int
	drain       <-chan struct{}
}

func newOperationGraph() *operationGraph {
	return &operationGraph{
		nodes:      map[operationNodeID]*operationNode{},
		dependents: map[operationNodeID][]operationNodeID{},
		indegree:   map[operationNodeID]int{},
		edges:      map[operationEdge]operationEdgeKind{},
	}
}

func (g *operationGraph) addNode(node *operationNode) error {
	if node == nil {
		return errors.New("operation graph: nil node")
	}
	if _, exists := g.nodes[node.id]; exists {
		return fmt.Errorf("operation graph: duplicate node %s", node.id)
	}
	g.nodes[node.id] = node
	g.indegree[node.id] = 0
	g.order = append(g.order, node.id)
	return nil
}

func (g *operationGraph) addEdge(from, to operationNodeID, kind operationEdgeKind) error {
	if _, ok := g.nodes[from]; !ok {
		return fmt.Errorf("operation graph: unknown edge source %s", from)
	}
	if _, ok := g.nodes[to]; !ok {
		return fmt.Errorf("operation graph: unknown edge target %s", to)
	}
	if from == to {
		return fmt.Errorf("operation graph: self cycle on %s", from)
	}
	edge := operationEdge{from: from, to: to}
	if _, exists := g.edges[edge]; exists {
		return nil
	}
	g.edges[edge] = kind
	g.dependents[from] = append(g.dependents[from], to)
	g.indegree[to]++
	return nil
}

func (g *operationGraph) validate() error {
	indeg := make(map[operationNodeID]int, len(g.indegree))
	maps.Copy(indeg, g.indegree)
	queue := make([]operationNodeID, 0, len(g.order))
	for _, id := range g.order {
		if indeg[id] == 0 {
			queue = append(queue, id)
		}
	}
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, dep := range g.dependents[cur] {
			indeg[dep]--
			if indeg[dep] == 0 {
				queue = append(queue, dep)
			}
		}
	}
	if visited != len(g.order) {
		return errors.New("operation graph: dependency cycle detected")
	}
	return nil
}

type opReadyItem struct {
	node  *operationNode
	index int
}

type opReadyQueue []opReadyItem

func (q opReadyQueue) Len() int           { return len(q) }
func (q opReadyQueue) Less(i, j int) bool { return q[i].index < q[j].index }
func (q opReadyQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *opReadyQueue) Push(x any)        { *q = append(*q, x.(opReadyItem)) }
func (q *opReadyQueue) Pop() any {
	old := *q
	n := len(old)
	item := old[n-1]
	*q = old[:n-1]
	return item
}

type opNodeResult struct {
	id  operationNodeID
	err error
}

func runOperationGraph(
	ctx context.Context, op *operationContext, graph *operationGraph, opts operationRunOptions,
) error {
	if graph == nil || len(graph.order) == 0 {
		return nil
	}
	if err := graph.validate(); err != nil {
		return err
	}
	parallelism := opts.parallelism
	if parallelism <= 0 {
		parallelism = DefaultParallelism
	}
	parallelism = min(parallelism, len(graph.order))

	indexByID := make(map[operationNodeID]int, len(graph.order))
	indegree := make(map[operationNodeID]int, len(graph.indegree))
	maps.Copy(indegree, graph.indegree)

	var readyQueue opReadyQueue
	for i, id := range graph.order {
		indexByID[id] = i
		if indegree[id] == 0 {
			heap.Push(&readyQueue, opReadyItem{node: graph.nodes[id], index: i})
		}
	}

	runCtx := ctx
	if op != nil && op.ctx != nil {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(op.ctx, cancel)
		defer stop()
	}

	ready := make(chan *operationNode)
	results := make(chan opNodeResult, parallelism*2)

	var wg sync.WaitGroup
	for range parallelism {
		wg.Go(func() {
			for node := range ready {
				err := executeOperationNode(runCtx, node)
				results <- opNodeResult{id: node.id, err: err}
			}
		})
	}

	var firstErr error
	halted := false
	drained := false
	canceled := false
	drainCh := opts.drain
	cancelCh := runCtx.Done()
	inFlight := 0
	dispatched := make(map[operationNodeID]bool, len(graph.order))
	heldLocks := map[string]bool{}
	waitingByLock := map[string]*opReadyQueue{}

	blockOnLock := func(lock string, item opReadyItem) {
		waiting := waitingByLock[lock]
		if waiting == nil {
			waiting = &opReadyQueue{}
			waitingByLock[lock] = waiting
		}
		heap.Push(waiting, item)
	}

	releaseLock := func(lock string) {
		delete(heldLocks, lock)
		waiting := waitingByLock[lock]
		if waiting == nil {
			return
		}
		for waiting.Len() > 0 {
			heap.Push(&readyQueue, heap.Pop(waiting).(opReadyItem))
		}
		delete(waitingByLock, lock)
	}

	nextReady := func() (opReadyItem, bool) {
		for readyQueue.Len() > 0 {
			item := heap.Pop(&readyQueue).(opReadyItem)
			if dispatched[item.node.id] {
				continue
			}
			if item.node.lock != "" && heldLocks[item.node.lock] {
				blockOnLock(item.node.lock, item)
				continue
			}
			return item, true
		}
		return opReadyItem{}, false
	}

	handleResult := func(res opNodeResult) {
		inFlight--
		node := graph.nodes[res.id]
		if node.lock != "" {
			releaseLock(node.lock)
		}
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			halted = true
			return
		}
		for _, dep := range graph.dependents[res.id] {
			indegree[dep]--
			if indegree[dep] == 0 {
				heap.Push(&readyQueue, opReadyItem{node: graph.nodes[dep], index: indexByID[dep]})
			}
		}
	}

	for {
		if !halted {
			select {
			case <-drainCh:
				halted = true
				drained = true
				drainCh = nil
			case <-cancelCh:
				halted = true
				canceled = true
				cancelCh = nil
			default:
			}
		}
		var next opReadyItem
		hasNext := false
		if !halted && inFlight < parallelism {
			next, hasNext = nextReady()
		}
		if hasNext {
			select {
			case ready <- next.node:
				dispatched[next.node.id] = true
				inFlight++
				if next.node.lock != "" {
					heldLocks[next.node.lock] = true
				}
			case res := <-results:
				heap.Push(&readyQueue, next)
				handleResult(res)
			case <-drainCh:
				heap.Push(&readyQueue, next)
				halted = true
				drained = true
				drainCh = nil
			case <-cancelCh:
				heap.Push(&readyQueue, next)
				halted = true
				canceled = true
				cancelCh = nil
			}
			continue
		}
		if inFlight == 0 {
			break
		}
		select {
		case res := <-results:
			handleResult(res)
		case <-drainCh:
			halted = true
			drained = true
			drainCh = nil
		case <-cancelCh:
			halted = true
			canceled = true
			cancelCh = nil
		}
	}

	close(ready)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	if drained {
		return ErrInterrupted
	}
	if canceled {
		return runCtx.Err()
	}
	if len(dispatched) != len(graph.order) {
		return errors.New("operation graph: scheduler exited with pending nodes")
	}
	return nil
}

func executeOperationNode(ctx context.Context, node *operationNode) error {
	if node.run == nil {
		return nil
	}
	nodeCtx := ctx
	if node.timeout > 0 {
		var cancel context.CancelFunc
		nodeCtx, cancel = context.WithTimeout(ctx, node.timeout)
		defer cancel()
	}
	return guardErr("running operation node", true, func() error {
		return node.run(nodeCtx)
	})
}

func lookupGeneration(mutatedUpstreams map[string]bool, dependencies []string) uint64 {
	for _, dep := range dependencies {
		if mutatedUpstreams[dep] {
			return 1
		}
	}
	return 0
}
