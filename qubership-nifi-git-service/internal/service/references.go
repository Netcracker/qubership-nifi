package service

import (
	"context"
	"errors"
	"maps"
	"sort"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

type childCoordinates struct {
	original map[string]any
	path     string
	version  string
}

// resolveChildren updates child coordinates only after all referenced versions are verified at head.
func (s Flows) resolveChildren(ctx context.Context, target entity.FlowImportResponse, head string, flow map[string]any, batchVersions map[string]string) error {
	var coordinates []childCoordinates
	err := visitCoordinates(flow, func(fields map[string]any) error {
		child, err := parseCoordinates(fields)
		if err == nil {
			coordinates = append(coordinates, child)
		}
		return err
	})
	if err != nil {
		return err
	}

	resolved := make(map[string]string)
	for i := range coordinates {
		child := &coordinates[i]
		sha, found := resolved[child.path]
		if !found {
			var inBatch bool
			sha, inBatch = batchVersions[child.path]
			switch {
			case inBatch && !entity.ValidGitSHA(sha):
				err = entity.ErrDependencyNotImported
			case inBatch:
				err = s.requireAncestor(ctx, target.Repository, sha, head)
			default:
				sha, err = s.resolveChild(ctx, head, child.path)
			}
			if err != nil {
				if errors.Is(err, entity.ErrChildFlowNotFound) || errors.Is(err, entity.ErrChildFlowVersionNotFound) ||
					errors.Is(err, entity.ErrDependencyNotImported) {
					return &entity.ChildReferenceError{Cause: err, Reference: maps.Clone(child.original)}
				}
				return err
			}
			resolved[child.path] = sha
		}
		child.version = sha
	}
	for _, child := range coordinates {
		delete(child.original, "storageLocation")
		child.original["branch"] = target.BranchName
		child.original["version"] = child.version
	}
	return nil
}

// visitCoordinates visits non-null versionedFlowCoordinates objects in deterministic order.
func visitCoordinates(value any, visit func(map[string]any) error) error {
	switch node := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(node))
		for key := range node {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			item := node[key]
			if key == "versionedFlowCoordinates" && item != nil {
				fields, ok := item.(map[string]any)
				if !ok {
					return entity.ErrInvalidCoordinates
				}
				if err := visit(fields); err != nil {
					return err
				}
			}
			if err := visitCoordinates(item, visit); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range node {
			if err := visitCoordinates(item, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseCoordinates(fields map[string]any) (childCoordinates, error) {
	bucket, valid := fields["bucketId"].(string)
	if !valid || !entity.ValidFlowSegment(bucket) {
		return childCoordinates{}, entity.ErrInvalidCoordinates
	}
	flow, valid := fields["flowId"].(string)
	if !valid || !entity.ValidFlowName(flow) {
		return childCoordinates{}, entity.ErrInvalidCoordinates
	}
	branch, valid := optionalCoordinate(fields, "branch")
	if !valid || (branch != "" && !entity.ValidSourceBranch(branch)) {
		return childCoordinates{}, entity.ErrInvalidCoordinates
	}
	if _, valid := optionalCoordinate(fields, "storageLocation"); !valid {
		return childCoordinates{}, entity.ErrInvalidCoordinates
	}
	return childCoordinates{original: fields, path: entity.FlowPath(bucket, flow)}, nil
}

func optionalCoordinate(fields map[string]any, key string) (string, bool) {
	value := fields[key]
	if value == nil {
		return "", true
	}
	text, ok := value.(string)
	return text, ok
}

func (s Flows) resolveChild(ctx context.Context, head, path string) (string, error) {
	file, err := s.git.FileMetadata(ctx, s.repository, head, path)
	if errors.Is(err, entity.ErrGitNotFound) || errors.Is(err, entity.ErrTargetPathConflict) {
		return "", entity.ErrChildFlowNotFound
	}
	if err != nil {
		return "", err
	}
	sha, err := s.git.FileVersion(ctx, s.repository, head, path, file)
	if errors.Is(err, entity.ErrGitNotFound) {
		return "", entity.ErrChildFlowVersionNotFound
	}
	return sha, err
}
