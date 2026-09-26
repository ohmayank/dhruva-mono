package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dhruva-mono/engine"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	maitri              = "maitri"
	twelveHourly        = "0 */12 * * *"
	sixHourly           = "0 */6 * * *"
	schedulePatchPath   = "gitops/maitri/patches/observation-aggregate-schedule.yaml"
	approvalHeader      = "X-Dhruva-Approval"
	maxRequestBodyBytes = 16 << 10
)

// demoPrincipalRoles is deliberately small. In the production design this
// lookup is replaced by the authenticated identity provider's role claims;
// the dashboard never gets to grant itself a role in either case.
var demoPrincipalRoles = map[string]string{
	"researcher@maitri.example":   "researcher",
	"maitri.research@dhruva.demo": "researcher",
}

type scheduleRequest struct {
	RequestID  string `json:"request_id"`
	Station    string `json:"station"`
	Schedule   string `json:"schedule"`
	ApprovedBy string `json:"approved_by"`
}

type scheduleResponse struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	Revision  string `json:"revision,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// changeRequest is the narrow public contract used by the dashboard. A client
// asks for an allowed schedule change, rather than supplying Kubernetes YAML.
type changeRequest struct {
	RequestID     string `json:"request_id"`
	Station       string `json:"station"`
	Workload      string `json:"workload"`
	Capability    string `json:"capability"`
	Schedule      string `json:"schedule"`
	Justification string `json:"justification,omitempty"`
	RequestedBy   string `json:"requested_by"`
	Role          string `json:"role"`
}

type requestRecord struct {
	changeRequest
	engine.Progress
}
type gatewayState = engine.State[requestRecord]
type changeRecord = engine.Record[changeRequest]

func (c changeRequest) ID() string          { return c.RequestID }
func (c changeRequest) Actor() string       { return c.RequestedBy }
func external(r changeRecord) requestRecord { return requestRecord{r.Change, r.Progress} }

type server struct {
	statePath     string
	core          *engine.Engine[changeRequest]
	approvalToken string
	worktree      string
	pushRemote    string
	demoControls  bool
}

func main() {
	approvalToken := os.Getenv("APPROVAL_TOKEN")
	if approvalToken == "" {
		log.Fatal("APPROVAL_TOKEN is required")
	}

	s := &server{approvalToken: approvalToken, worktree: env("GIT_WORKTREE", "."), pushRemote: env("GIT_PUSH_REMOTE", "station"), statePath: env("GATEWAY_STATE", "../gateway-state.json"), demoControls: os.Getenv("DEMO_DIRECT_CONTROLS") == "1"}
	if err := s.loadState(); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.retryLoop(ctx)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /v1/approved-schedule-changes", s.createScheduleChange)
	mux.HandleFunc("POST /v1/change-requests", s.createChangeRequest)
	mux.HandleFunc("GET /v1/change-requests", s.listChangeRequests)
	mux.HandleFunc("GET /v1/change-requests/", s.getChangeRequest)
	mux.HandleFunc("POST /v1/change-requests/", s.decideChangeRequest)
	mux.HandleFunc("POST /v1/link", s.setLink)
	mux.HandleFunc("GET /v1/state", s.getState)
	mux.HandleFunc("GET /v1/dashboard", s.getDashboard)
	mux.HandleFunc("POST /v1/demo/summary-frequency", s.setDemoSummaryFrequency)

	addr := ":" + env("PORT", "8080")
	if s.demoControls {
		addr = "127.0.0.1" + addr
	}
	log.Printf("desired-state patch service listening on %s", addr)
	if err := http.ListenAndServe(addr, browserCORS(mux)); err != nil {
		log.Fatal(err)
	}
}

// setDemoSummaryFrequency gives the local demo a direct control without
// distributing the approval token to the browser. It is disabled by default
// and only reachable through a loopback-bound server.
func (s *server) setDemoSummaryFrequency(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if !s.demoControls || err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		allowed := false
		for _, candidate := range strings.Split(env("CORS_ORIGINS", "http://localhost:5173,http://127.0.0.1:5173"), ",") {
			allowed = allowed || origin == strings.TrimSpace(candidate)
		}
		if !allowed {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
	}
	var input struct {
		Hours int `json:"hours"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input); err != nil || (input.Hours != 6 && input.Hours != 12) {
		http.Error(w, "hours must be 6 or 12", http.StatusUnprocessableEntity)
		return
	}
	schedule := sixHourly
	if input.Hours == 12 {
		schedule = twelveHourly
	}
	id := fmt.Sprintf("console-%d", time.Now().UTC().UnixNano())

	request := changeRequest{RequestID: id, Station: maitri, Workload: "observation-aggregate", Capability: "aggregation-schedule", Schedule: schedule, RequestedBy: "local-demo-console"}
	record, _, err := s.core.ApplyApproved(request, request.RequestedBy)
	respond(w, http.StatusOK, record, err)
}

func respond(w http.ResponseWriter, status int, r changeRecord, err error) {
	if err != nil {
		switch {
		case errors.Is(err, engine.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, engine.ErrInvalid):
			status = http.StatusUnprocessableEntity
		case errors.Is(err, engine.ErrConflict):
			status = http.StatusConflict
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		r.Reason = err.Error()
		if r.Status == "" {
			r.Status = "rejected"
		}
	}
	writeRequestJSON(w, status, external(r))
}
func (s *server) createChangeRequest(w http.ResponseWriter, r *http.Request) {
	var request changeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)).Decode(&request); err != nil {
		writeRequestJSON(w, http.StatusBadRequest, requestRecord{Progress: engine.Progress{Status: "rejected", Reason: "invalid request"}})
		return
	}

	record, created, err := s.core.Submit(request)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	respond(w, status, record, err)
}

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

func (s *server) getChangeRequest(w http.ResponseWriter, r *http.Request) {
	id, action := requestPath(r.URL.Path)
	if id == "" || action != "" {
		http.NotFound(w, r)
		return
	}

	record, found := s.core.Snapshot().Requests[id]
	if !found {
		http.NotFound(w, r)
		return
	}
	writeRequestJSON(w, http.StatusOK, external(record))
}

func (s *server) listChangeRequests(w http.ResponseWriter, _ *http.Request) {

	records := make([]requestRecord, 0)
	for _, r := range s.core.Snapshot().Requests {
		records = append(records, external(r))
	}
	writeRequestJSON(w, http.StatusOK, records)
}

func (s *server) decideChangeRequest(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeRequestJSON(w, http.StatusUnauthorized, requestRecord{Progress: engine.Progress{Status: "rejected", Reason: "missing or invalid approval"}})
		return
	}
	id, action := requestPath(r.URL.Path)
	if id == "" || (action != "approve" && action != "reject" && action != "outcome") {
		http.NotFound(w, r)
		return
	}
	var decision engine.Decision
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&decision); err != nil {
		http.Error(w, "invalid decision", http.StatusBadRequest)
		return
	}

	record, err := s.core.Decide(id, action, decision)
	respond(w, http.StatusOK, record, err)
}

func requestPath(path string) (id, action string) {
	parts := strings.Split(strings.TrimPrefix(path, "/v1/change-requests/"), "/")
	if len(parts) == 0 || parts[0] == "" || len(parts) > 2 {
		return "", ""
	}
	if len(parts) == 2 {
		return parts[0], parts[1]
	}
	return parts[0], ""
}

func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) createScheduleChange(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(approvalHeader)), []byte(s.approvalToken)) != 1 {
		writeJSON(w, http.StatusUnauthorized, scheduleResponse{Status: "rejected", Reason: "missing or invalid approval"})
		return
	}

	var request scheduleRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, scheduleResponse{Status: "rejected", Reason: "invalid request"})
		return
	}
	if err := validate(request); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, scheduleResponse{RequestID: request.RequestID, Status: "rejected", Reason: err.Error()})
		return
	}

	record, alreadyGenerated, err := s.core.ApplyApproved(changeRequest{RequestID: request.RequestID, Station: request.Station, Schedule: request.Schedule, Workload: "observation-aggregate", Capability: "aggregation-schedule", RequestedBy: request.ApprovedBy}, request.ApprovedBy)
	revision := record.Revision
	if errors.Is(err, engine.ErrStore) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err != nil {
		log.Printf("request %s failed: %v", request.RequestID, err)
		writeJSON(w, http.StatusConflict, scheduleResponse{RequestID: request.RequestID, Status: "rejected", Reason: err.Error()})
		return
	}
	if alreadyGenerated {
		writeJSON(w, http.StatusOK, scheduleResponse{RequestID: request.RequestID, Status: "already-generated", Revision: revision})
		return
	}
	writeJSON(w, http.StatusCreated, scheduleResponse{RequestID: request.RequestID, Status: "awaiting-sync", Revision: revision})
}

func validate(request scheduleRequest) error {
	if strings.TrimSpace(request.RequestID) == "" {
		return errors.New("request_id is required")
	}
	if request.Station != maitri {
		return fmt.Errorf("station must be %q", maitri)
	}
	if !allowedSchedule(request.Schedule) {
		return fmt.Errorf("schedule must be %q or %q", twelveHourly, sixHourly)
	}
	if strings.TrimSpace(request.ApprovedBy) == "" {
		return errors.New("approved_by is required")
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

func (s *server) loadState() error {
	core, err := engine.Open[changeRequest](fileStore{s.statePath}, gitAdapter{s.worktree, s.pushRemote})
	s.core = core
	return err
}

type fileStore struct{ statePath string }

func (s fileStore) Load() (engine.State[changeRecord], error) {
	var wire gatewayState
	data, err := os.ReadFile(s.statePath)
	if errors.Is(err, os.ErrNotExist) {
		err = s.Save(engine.State[changeRecord]{})
	} else if err == nil {
		err = json.Unmarshal(data, &wire)
	}
	return engine.MapState(wire, func(r requestRecord) changeRecord { return changeRecord{Change: r.changeRequest, Progress: r.Progress} }), err
}

func (s fileStore) Save(state engine.State[changeRecord]) error {
	data, err := json.MarshalIndent(engine.MapState(state, external), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.statePath), 0o750); err != nil {
		return err
	}
	temporary := s.statePath + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, s.statePath)
}

func (s *server) retryLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:

			if err := s.core.Retry(); err != nil {
				log.Printf("retry: %v", err)
			}
		}
	}
}

func (s *server) authorized(r *http.Request) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get(approvalHeader)), []byte(s.approvalToken)) == 1
}

func (s *server) setLink(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var input struct {
		Up *bool `json:"up"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input); err != nil || input.Up == nil {
		http.Error(w, "expected up boolean", http.StatusBadRequest)
		return
	}

	if err := s.core.SetLink(*input.Up); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeRequestJSON(w, http.StatusOK, engine.MapState(s.core.Snapshot(), external))
}

// getDashboard exposes only the read-only state needed by the browser. Approval
// and link-control endpoints still require the server-side approval token.
func (s *server) getDashboard(w http.ResponseWriter, _ *http.Request) {

	state := engine.MapState(s.core.Snapshot(), external)
	records := make([]requestRecord, 0, len(state.Requests))
	for _, record := range state.Requests {
		records = append(records, record)
	}
	currentSchedule := ""
	if patch, err := os.ReadFile(filepath.Join(s.worktree, schedulePatchPath)); err == nil {
		for _, schedule := range []string{twelveHourly, sixHourly} {
			if string(patch) == schedulePatch(schedule) {
				currentSchedule = schedule
			}
		}
	}
	writeRequestJSON(w, http.StatusOK, map[string]any{
		"workload":              map[string]string{"station": maitri, "kind": "CronJob", "name": "observation-aggregate", "desired_schedule": currentSchedule},
		"link_up":               state.LinkUp,
		"link_changed_at":       state.LinkChangedAt,
		"pending_revision":      state.Pending,
		"delivered_revision":    state.Delivered,
		"delivery_attempts":     state.Attempts,
		"last_error":            state.LastError,
		"requests":              records,
		"demo_controls_enabled": s.demoControls,
	})
}

func browserCORS(next http.Handler) http.Handler {
	origins := strings.Split(env("CORS_ORIGINS", "http://localhost:5173,http://127.0.0.1:5173"), ",")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		for _, allowed := range origins {
			if origin != "" && origin == strings.TrimSpace(allowed) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
				w.Header().Set("Vary", "Origin")
				break
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) getState(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	writeRequestJSON(w, http.StatusOK, engine.MapState(s.core.Snapshot(), external))
}

func schedulePatch(schedule string) string {
	return "apiVersion: batch/v1\nkind: CronJob\nmetadata:\n  name: observation-aggregate\nspec:\n  schedule: \"" + schedule + "\"\n"
}

func allowedSchedule(schedule string) bool {
	return schedule == twelveHourly || schedule == sixHourly
}

func writeJSON(w http.ResponseWriter, status int, value scheduleResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeRequestJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
