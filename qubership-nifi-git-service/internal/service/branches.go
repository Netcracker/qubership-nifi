package service

import (
	"context"
	"errors"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

type GitProvider interface {
	CheckRepository(context.Context, string) error
	BranchSHA(context.Context, string, string) (string, error)
	CreateBranch(context.Context, string, string, string) (string, error)
}

type Branches struct {
	providerName      string
	defaultRepository string
	defaultSource     string
	git               GitProvider
}

func NewBranches(provider, repository string, git GitProvider) Branches {
	source := "main"
	if provider == "gitlab" {
		source = "master"
	}
	return Branches{providerName: provider, defaultRepository: repository, defaultSource: source, git: git}
}

func (s Branches) Ensure(ctx context.Context, request entity.BranchRequest) (entity.BranchResponse, error) {
	target := entity.BranchResponse{
		Provider:   s.providerName,
		Repository: s.defaultRepository,
		BranchName: "nifi-" + request.Namespace,
	}
	if request.Repository != nil {
		target.Repository = *request.Repository
	}
	source := s.defaultSource
	if request.SourceBranch != nil {
		source = *request.SourceBranch
	}
	if !entity.ValidNamespace(request.Namespace) ||
		!entity.ValidRepository(s.providerName, target.Repository) || !entity.ValidSourceBranch(source) {
		return entity.BranchResponse{}, entity.ErrInvalidBranchRequest
	}

	sha, err := s.git.BranchSHA(ctx, target.Repository, target.BranchName)
	if err == nil {
		target.CommitSHA = sha
		return target, nil
	}
	if !errors.Is(err, entity.ErrGitNotFound) {
		return entity.BranchResponse{}, err
	}

	sha, err = s.git.BranchSHA(ctx, target.Repository, source)
	if errors.Is(err, entity.ErrGitNotFound) {
		failure := s.missingSource(ctx, target.Repository)
		if errors.Is(failure, entity.ErrSourceBranchNotFound) {
			return s.confirmTarget(ctx, target, failure)
		}
		return entity.BranchResponse{}, failure
	}
	if err != nil {
		return entity.BranchResponse{}, err
	}

	target.CommitSHA, err = s.git.CreateBranch(ctx, target.Repository, target.BranchName, sha)
	if err == nil {
		target.BranchCreated = true
		return target, nil
	}
	if errors.Is(err, entity.ErrBranchForbidden) {
		return entity.BranchResponse{}, err
	}
	return s.confirmTarget(ctx, target, err)
}

func (s Branches) confirmTarget(ctx context.Context, target entity.BranchResponse, failure error) (entity.BranchResponse, error) {
	sha, err := s.git.BranchSHA(ctx, target.Repository, target.BranchName)
	if err != nil {
		return entity.BranchResponse{}, failure
	}
	target.CommitSHA = sha
	return target, nil
}

func (s Branches) missingSource(ctx context.Context, repository string) error {
	err := s.git.CheckRepository(ctx, repository)
	if errors.Is(err, entity.ErrGitNotFound) {
		return entity.ErrRepositoryNotFound
	}
	if err != nil {
		return err
	}
	return entity.ErrSourceBranchNotFound
}
