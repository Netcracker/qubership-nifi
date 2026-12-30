package service

import (
	"context"
	"slices"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

type dependencyVisitState uint8

const (
	flowUnvisited dependencyVisitState = iota
	flowVisiting
	flowVisited
)

type dependencyFrame struct {
	flowIndex int
	nextChild int
}

// orderBatchFlows returns validated flows in dependency order, with children before parents.
// References to flows outside the archive do not affect the order. A cycle rejects the entire batch.
// Root traversal uses repository path order so the result is independent of ZIP entry order.
func orderBatchFlows(ctx context.Context, flows []batchFlow) ([]batchFlow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sorted := slices.Clone(flows)
	slices.SortFunc(sorted, func(a, b batchFlow) int { return strings.Compare(a.path, b.path) })
	indices := make(map[string]int, len(sorted))
	for i, flow := range sorted {
		indices[flow.path] = i
	}

	states := make([]dependencyVisitState, len(sorted))
	ordered := make([]batchFlow, 0, len(sorted))
	var stack []dependencyFrame
	for i := range sorted {
		if states[i] != flowUnvisited {
			continue
		}
		states[i] = flowVisiting
		stack = append(stack, dependencyFrame{flowIndex: i})
		for len(stack) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			current := &stack[len(stack)-1]
			flow := sorted[current.flowIndex]
			if current.nextChild == len(flow.childPaths) {
				states[current.flowIndex] = flowVisited
				ordered = append(ordered, flow)
				stack = stack[:len(stack)-1]
				continue
			}
			childPath := flow.childPaths[current.nextChild]
			current.nextChild++
			childIndex, inArchive := indices[childPath]
			if !inArchive {
				continue
			}
			switch states[childIndex] {
			case flowUnvisited:
				states[childIndex] = flowVisiting
				stack = append(stack, dependencyFrame{flowIndex: childIndex})
			case flowVisiting:
				return nil, dependencyCycleError(sorted, stack, childIndex)
			}
		}
	}
	return ordered, nil
}

func dependencyCycleError(flows []batchFlow, stack []dependencyFrame, childIndex int) error {
	// A flow in the visiting state is always present on the active stack.
	start := slices.IndexFunc(stack, func(frame dependencyFrame) bool { return frame.flowIndex == childIndex })
	cycle := make([]string, 0, len(stack)-start+1)
	for _, frame := range stack[start:] {
		cycle = append(cycle, flows[frame.flowIndex].path)
	}
	cycle = append(cycle, flows[childIndex].path)
	return &entity.BatchArchiveError{
		Cause:   entity.ErrInvalidFlowDependencies,
		Message: "The archive contains a cyclic flow dependency: " + strings.Join(cycle, " -> ") + ".",
	}
}
