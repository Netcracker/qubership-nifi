package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

func TestOrderBatchFlows(t *testing.T) {
	const (
		a = "nifi/versioned-flows/bucket/a.json"
		b = "nifi/versioned-flows/bucket/b.json"
		c = "nifi/versioned-flows/bucket/c.json"
		d = "nifi/versioned-flows/bucket/d.json"
		e = "nifi/versioned-flows/bucket/e.json"
		f = "nifi/versioned-flows/external/f.json"
	)
	tests := []struct {
		name  string
		flows []batchFlow
		want  []string
	}{
		{
			name:  "independent flows in path order",
			flows: []batchFlow{{path: c}, {path: a}, {path: b}},
			want:  []string{a, b, c},
		},
		{
			name: "parent before child in archive",
			flows: []batchFlow{
				{path: a, childPaths: []string{b}},
				{path: b},
			},
			want: []string{b, a},
		},
		{
			name: "three levels of dependencies",
			flows: []batchFlow{
				{path: a, childPaths: []string{b}},
				{path: b, childPaths: []string{c}},
				{path: c},
			},
			want: []string{c, b, a},
		},
		{
			name: "shared child and independent flow with external dependency",
			flows: []batchFlow{
				{path: a, childPaths: []string{b, c}},
				{path: e, childPaths: []string{f}},
				{path: c, childPaths: []string{d}},
				{path: b, childPaths: []string{d}},
				{path: d},
			},
			want: []string{d, b, c, a, e},
		},
		{
			name: "several disconnected dependency components",
			flows: []batchFlow{
				{path: e},
				{path: a, childPaths: []string{c}},
				{path: b, childPaths: []string{d}},
				{path: c},
				{path: d},
			},
			want: []string{c, a, d, b, e},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reversed := slices.Clone(tt.flows)
			slices.Reverse(reversed)
			for _, input := range [][]batchFlow{tt.flows, reversed} {
				originalPaths := batchFlowPaths(input)
				ordered, err := orderBatchFlows(t.Context(), input)
				if err != nil {
					t.Fatalf("orderBatchFlows(%v): %v", originalPaths, err)
				}
				if got := batchFlowPaths(ordered); !slices.Equal(got, tt.want) {
					t.Errorf("orderBatchFlows(%v) = %v, want %v", originalPaths, got, tt.want)
				}
				if got := batchFlowPaths(input); !slices.Equal(got, originalPaths) {
					t.Errorf("input flow order = %v, want %v", got, originalPaths)
				}
			}
		})
	}
}

func TestOrderBatchFlowsFromArchive(t *testing.T) {
	const parentJSON = `{"processGroups":[
		{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"customer"}},
		{"versionedFlowCoordinates":{"bucketId":"external","flowId":"lookup"}}]}`
	archive := makeBatchZIP(t,
		batchZIPEntry{name: "orders/parent.json", content: parentJSON},
		batchZIPEntry{name: "billing/parent.json", content: parentJSON},
		batchZIPEntry{name: "shared/customer.json", content: `{}`},
	)
	flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
	if err != nil {
		t.Fatalf("readBatchArchive(): %v", err)
	}
	ordered, err := orderBatchFlows(t.Context(), flows)
	if err != nil {
		t.Fatalf("orderBatchFlows(): %v", err)
	}
	wantPaths := []string{
		"nifi/versioned-flows/shared/customer.json",
		"nifi/versioned-flows/billing/parent.json",
		"nifi/versioned-flows/orders/parent.json",
	}
	if got := batchFlowPaths(ordered); !slices.Equal(got, wantPaths) {
		t.Fatalf("orderBatchFlows() = %v, want %v", got, wantPaths)
	}
	var entryPaths []string
	for _, flow := range ordered {
		entryPaths = append(entryPaths, flow.entry.Name)
	}
	wantEntries := []string{"shared/customer.json", "billing/parent.json", "orders/parent.json"}
	if !slices.Equal(entryPaths, wantEntries) {
		t.Errorf("ordered ZIP entries = %v, want %v", entryPaths, wantEntries)
	}
	wantChildren := []string{"nifi/versioned-flows/shared/customer.json", "nifi/versioned-flows/external/lookup.json"}
	for _, parent := range ordered[1:] {
		if !slices.Equal(parent.childPaths, wantChildren) {
			t.Errorf("%q child paths = %v, want %v", parent.path, parent.childPaths, wantChildren)
		}
	}
}

func TestOrderBatchFlowsRejectsCycles(t *testing.T) {
	const (
		a = "nifi/versioned-flows/bucket/a.json"
		b = "nifi/versioned-flows/bucket/b.json"
		c = "nifi/versioned-flows/bucket/c.json"
		d = "nifi/versioned-flows/bucket/d.json"
		e = "nifi/versioned-flows/bucket/e.json"
	)
	tests := []struct {
		name      string
		flows     []batchFlow
		wantCycle []string
	}{
		{
			name:      "self-reference",
			flows:     []batchFlow{{path: a, childPaths: []string{a}}},
			wantCycle: []string{a, a},
		},
		{
			name: "two-flow cycle",
			flows: []batchFlow{
				{path: b, childPaths: []string{a}},
				{path: a, childPaths: []string{b}},
			},
			wantCycle: []string{a, b, a},
		},
		{
			name: "three-flow cycle",
			flows: []batchFlow{
				{path: c, childPaths: []string{a}},
				{path: a, childPaths: []string{b}},
				{path: b, childPaths: []string{c}},
			},
			wantCycle: []string{a, b, c, a},
		},
		{
			name: "cycle in a disconnected component after an independent flow",
			flows: []batchFlow{
				{path: a},
				{path: b, childPaths: []string{c}},
				{path: c, childPaths: []string{d}},
				{path: d, childPaths: []string{e}},
				{path: e, childPaths: []string{c}},
			},
			wantCycle: []string{c, d, e, c},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ordered, err := orderBatchFlows(t.Context(), tt.flows)
			var failure *entity.BatchArchiveError
			if ordered != nil || !errors.Is(err, entity.ErrInvalidFlowDependencies) || !errors.As(err, &failure) {
				t.Fatalf("orderBatchFlows() = %v, %v; want nil, invalid flow dependencies error", ordered, err)
			}
			wantMessage := "The archive contains a cyclic flow dependency: " + strings.Join(tt.wantCycle, " -> ") + "."
			if err.Error() != wantMessage {
				t.Errorf("dependency error = %q, want %q", err.Error(), wantMessage)
			}
		})
	}
}

func TestOrderBatchFlowsHandlesLongDependencyChain(t *testing.T) {
	const count = 2048
	flows := make([]batchFlow, count)
	for i := range flows {
		flows[i].path = fmt.Sprintf("nifi/versioned-flows/bucket/flow-%04d.json", i)
	}
	for i := range flows[:count-1] {
		flows[i].childPaths = []string{flows[i+1].path}
	}
	ordered, err := orderBatchFlows(t.Context(), flows)
	if err != nil || len(ordered) != count {
		t.Fatalf("orderBatchFlows() for chain = %d flows, %v; want %d flows, nil", len(ordered), err, count)
	}
	for i, flow := range ordered {
		if want := flows[count-1-i].path; flow.path != want {
			t.Fatalf("ordered flow at %d = %q, want %q", i, flow.path, want)
		}
	}
}

func TestOrderBatchFlowsStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	flows := []batchFlow{{path: "nifi/versioned-flows/bucket/flow.json"}}
	ordered, err := orderBatchFlows(ctx, flows)
	if ordered != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("orderBatchFlows() with canceled context = %v, %v; want nil, context.Canceled", ordered, err)
	}
}

func batchFlowPaths(flows []batchFlow) []string {
	paths := make([]string, len(flows))
	for i, flow := range flows {
		paths[i] = flow.path
	}
	return paths
}
