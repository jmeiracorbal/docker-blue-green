package deploy

import (
	"time"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Failure contains only engine-defined categories and explicitly validated
// observations. A process error's text and output are never part of it.
type Failure struct {
	Phase       string          `json:"phase"`
	Operation   string          `json:"operation"`
	Kind        string          `json:"kind"`
	Explanation string          `json:"explanation"`
	Service     string          `json:"service,omitempty"`
	ExitCode    *int            `json:"exit_code,omitempty"`
	Services    []serviceStatus `json:"services,omitempty"`
}

type serviceStatus struct {
	Service  string `json:"service"`
	State    string `json:"state"`
	Health   string `json:"health"`
	ExitCode int    `json:"exit_code"`
}

func (f *Failure) Error() string {
	data, _ := json.Marshal(f)
	return string(data)
}

// Is preserves the public cancellation contract without retaining an unsafe
// process error or exposing its output through Unwrap.
func (f *Failure) Is(target error) bool {
	return (target == context.DeadlineExceeded && f.Kind == "timeout") ||
		(target == context.Canceled && f.Kind == "canceled")
}

func safeFailure(ctx context.Context, phase, operation, kind, explanation string, err error) *Failure {
	f := &Failure{Phase:phase, Operation:operation, Kind:kind, Explanation:explanation}
	var process *exec.ExitError
	if errors.As(err, &process) {
		code := process.ExitCode()
		f.ExitCode = &code
	}
	var contextErr error
	if ctx != nil { contextErr = ctx.Err() }
	switch {
	case errors.Is(contextErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		f.Kind, f.Explanation = "timeout", "operation exceeded its deadline"
	case errors.Is(contextErr, context.Canceled) || errors.Is(err, context.Canceled):
		f.Kind, f.Explanation = "canceled", "operation was canceled"
	}
	return f
}

// RemoteEnvironmentFailure deliberately omits filesystem details and local
// environment contents from the release runner's diagnostic stream.
func RemoteEnvironmentFailure() *Failure {
	return safeFailure(nil, "preflight", "project_environment", "configuration", "registered private project environment is unavailable or invalid", nil)
}

var containerIDPattern = regexp.MustCompile("^[a-f0-9]{12,64}$")

func (c Controller) composeFailure(ctx context.Context, root, compose string, r Release, slot string, args []string, err error, inspect bool) *Failure {
	phase := "application"
	if filepath.Base(filepath.Dir(compose)) == "infrastructure" {
		phase = "infrastructure"
	}
	operation := "compose"
	if len(args) > 0 {
		switch args[0] {
		case "up", "down", "pull", "run", "ps", "config":
			operation = args[0]
		}
	}
	f := safeFailure(ctx, phase, operation, "indeterminate", "Docker Compose operation failed; cause could not be established", err)
	if inspect && operation == "up" && f.Kind != "timeout" && f.Kind != "canceled" && ctx.Err() == nil {
		inspectionCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		f.Services = c.inspectFailedServices(inspectionCtx, root, compose, r, slot)
		for _, service := range f.Services {
			if service.State == "exited" || service.State == "dead" || service.Health == "unhealthy" {
				f.Kind, f.Explanation = "startup", "a service exited or reported an unhealthy state"
				break
			}
		}
	}
	return f
}

// Inspect only selected container metadata. No logs, environment variables,
// commands or complete Docker inspection documents leave the server.
func (c Controller) inspectFailedServices(ctx context.Context, root, compose string, r Release, slot string) []serviceStatus {
	env := c.environment(r, slot)
	ids, err := c.Runner.Output(ctx, root, env, "docker", c.composeArgs(compose, "ps", "-a", "-q")...)
	if err != nil { return nil }
	const format = "{{index .Config.Labels \"com.docker.compose.service\"}}\t{{.State.Status}}\t{{.State.ExitCode}}\t{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}"
	var statuses []serviceStatus
	for _, id := range strings.Fields(ids) {
		if !containerIDPattern.MatchString(id) { continue }
		output, err := c.Runner.Output(ctx, root, env, "docker", "inspect", "--format", format, id)
		if err != nil { continue }
		fields := strings.Split(output, "\t")
		if len(fields) != 4 || !servicePattern.MatchString(fields[0]) { continue }
		switch fields[1] {
		case "created", "running", "paused", "restarting", "removing", "exited", "dead":
		default: continue
		}
		switch fields[3] {
		case "none", "starting", "healthy", "unhealthy":
		default: continue
		}
		code, err := strconv.Atoi(fields[2])
		if err != nil || code < 0 { continue }
		statuses = append(statuses, serviceStatus{fields[0], fields[1], fields[3], code})
	}
	sort.Slice(statuses, func(i,j int) bool {
		a,b := statuses[i],statuses[j]
		if a.Service != b.Service { return a.Service < b.Service }
		if a.State != b.State { return a.State < b.State }
		if a.Health != b.Health { return a.Health < b.Health }
		return a.ExitCode < b.ExitCode
	})
	return statuses
}
