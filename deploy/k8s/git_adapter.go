package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func (gitAdapter) Validate(request changeRequest) error {
	if strings.TrimSpace(request.RequestID) == "" || strings.TrimSpace(request.RequestedBy) == "" {
		return errors.New("request_id and requested_by are required")
	}
	if request.Station != maitri || request.Workload != "observation-aggregate" {
		return errors.New("requested workload is not exposed at this station")
	}
	if request.Capability != "aggregation-schedule" || !allowedSchedule(request.Schedule) {
		return errors.New("requested capability or parameter is not allowed")
	}
	role, found := demoPrincipalRoles[request.RequestedBy]
	if !found || request.Role != role || role != "researcher" {
		return errors.New("role is not allowed to request this capability")
	}
	return nil
}

type gitAdapter struct{ worktree, pushRemote string }

func (s gitAdapter) Stage(request changeRequest, approver, pending string) (string, bool, error) {
	if request.Station != maitri || request.Workload != "observation-aggregate" || request.Capability != "aggregation-schedule" || !allowedSchedule(request.Schedule) {
		return "", false, errors.New("unsupported workload change")
	}
	repo, err := git.PlainOpen(s.worktree)
	if err != nil {
		return "", false, fmt.Errorf("open desired-state repository: %w", err)
	}
	if _, err := repo.Head(); err != nil {
		return "", false, errors.New("desired-state repository must have an initial commit")
	}

	worktree, err := repo.Worktree()
	if err != nil {
		return "", false, fmt.Errorf("open desired-state worktree: %w", err)
	}
	status, err := worktree.Status()
	if err != nil {
		return "", false, fmt.Errorf("check desired-state worktree: %w", err)
	}
	if !status.IsClean() {
		return "", false, errors.New("desired-state worktree is not clean")
	}

	patchFile := filepath.Join(s.worktree, schedulePatchPath)
	current, err := os.ReadFile(patchFile)
	if err != nil {
		return "", false, fmt.Errorf("read allow-listed patch: %w", err)
	}
	hours := 6
	if request.Schedule == twelveHourly {
		hours = 12
	}
	message := fmt.Sprintf("maitri: set aggregation schedule to every %d hours\n\nRequest: %s\nApproved by: %s", hours, request.RequestID, approver)
	desired := schedulePatch(request.Schedule)
	if string(current) == desired {
		head, err := repo.Head()
		if err != nil {
			return "", false, err
		}
		// A previous attempt may have committed before the state save failed.
		commit, err := repo.CommitObject(head.Hash())
		if err != nil {
			return "", false, err
		}
		retry := commit.Message == message && commit.Author.Email == "patch-service@dhruva.local"
		return head.Hash().String(), !retry, nil
	}

	if pending != "" {
		return "", false, errors.New("another revision is awaiting delivery")
	}
	if string(current) != schedulePatch(twelveHourly) && string(current) != schedulePatch(sixHourly) {
		return "", false, errors.New("allow-listed patch has an unsupported schedule")
	}
	if err := os.WriteFile(patchFile, []byte(desired), 0o640); err != nil {
		return "", false, fmt.Errorf("write allow-listed patch: %w", err)
	}
	if _, err := worktree.Add(schedulePatchPath); err != nil {
		return "", false, fmt.Errorf("stage allow-listed patch: %w", err)
	}
	hash, err := worktree.Commit(message,
		&git.CommitOptions{Author: &object.Signature{Name: "dhruva-patch-service", Email: "patch-service@dhruva.local", When: time.Now().UTC()}},
	)
	if err != nil {
		return "", false, fmt.Errorf("commit desired-state revision: %w", err)
	}

	return hash.String(), false, nil
}

func (s gitAdapter) Publish(revision string) error {
	repo, err := git.PlainOpen(s.worktree)
	if err != nil {
		return err
	}
	head, err := repo.Head()
	if err != nil {
		return err
	}
	if head.Hash().String() != revision {
		return errors.New("revision changed before delivery")
	}
	if s.pushRemote == "" {
		return nil
	}
	if _, err := repo.Remote(s.pushRemote); err != nil {
		return fmt.Errorf("configured Git remote %q: %w", s.pushRemote, err)
	}
	err = repo.Push(&git.PushOptions{
		RemoteName: s.pushRemote,
		RefSpecs:   []config.RefSpec{config.RefSpec(head.Name().String() + ":" + head.Name().String())},
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("publish desired-state revision: %w", err)
	}
	return nil
}

func schedulePatch(schedule string) string {
	return "apiVersion: batch/v1\nkind: CronJob\nmetadata:\n  name: observation-aggregate\nspec:\n  schedule: \"" + schedule + "\"\n"
}

func allowedSchedule(schedule string) bool {
	return schedule == twelveHourly || schedule == sixHourly
}
