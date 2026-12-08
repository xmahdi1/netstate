package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xmahdi1/netstate/internal/api"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const remoteUsage = "Usage: netstate --server URL --token-file FILE [--ca-file FILE] [--workspace ID] <command> [options]"

const remoteCommands = "Commands: health, ready, drivers, workspaces, workspace, devices, validate, compile, plan, show, approve, apply, rollback, job, job-events"

const exitRemoteTransport = 7

var (
	remoteUUID     = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	remoteDigest   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	remoteRevision = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	remoteKey      = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
)

func isRemoteFlag(arg string) bool {
	name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	if !strings.HasPrefix(arg, "-") {
		return false
	}
	switch name {
	case "server", "workspace", "ca-file", "token-file", "timeout":
		return true
	default:
		return false
	}
}

func remoteCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("remote", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	address := flags.String("server", "", "NetState server URL")
	token := flags.String("token-file", "", "file containing the API token")
	ca := flags.String("ca-file", "", "PEM trust anchors for a private CA")
	workspace := flags.String("workspace", "", "server-issued workspace UUID")
	timeout := flags.Duration("timeout", 30*time.Second, "time limit for the remote command")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, remoteUsage)
			fmt.Fprintln(stdout, remoteCommands)
			flags.SetOutput(stdout)
			flags.PrintDefaults()
			return exitSuccess
		}
		return cliError(stderr, exitUsage, err)
	}
	if *address == "" || *token == "" || *timeout <= 0 || flags.NArg() == 0 {
		return cliError(stderr, exitUsage, errors.New(remoteUsage))
	}
	call, err := parseRemoteCall(flags.Arg(0), flags.Args()[1:], *workspace, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return exitSuccess
	}
	if err != nil {
		return cliError(stderr, exitUsage, err)
	}
	client, err := api.NewClient(*address, *token, *ca)
	if err != nil {
		return cliError(stderr, exitUsage, err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	data, status, err := call.run(ctx, client)
	if err != nil {
		return cliError(stderr, status, err)
	}
	var result bytes.Buffer
	if err = json.Indent(&result, bytes.TrimSpace(data), "", "  "); err == nil {
		result.WriteByte('\n')
		_, err = result.WriteTo(stdout)
	}
	return outputResult(stderr, status, err)
}

type remoteCall struct {
	method string
	route  string
	query  url.Values
	key    string
	body   any
	wait   bool
}

func parseRemoteCall(command string, args []string, workspace string, stdout io.Writer) (remoteCall, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	call := remoteCall{method: http.MethodGet}
	var revision, id, key, approval, cursor string
	var limit int
	var runID int64
	var snapshots []int64
	var targets []api.DeviceRef
	var forApply, highRisk bool
	switch command {
	case "health", "ready":
		call.route = command + "z"
	case "drivers", "workspaces", "workspace", "devices", "job-events", "show", "job":
	case "validate", "compile", "plan", "rollback":
		flags.StringVar(&revision, "revision", "", "workspace revision returned by the API")
	default:
		if command != "approve" && command != "apply" {
			return call, errors.New(remoteCommands)
		}
	}
	switch command {
	case "drivers", "workspaces", "devices", "job-events":
		flags.StringVar(&cursor, "cursor", "", "nextCursor from the previous page")
		flags.IntVar(&limit, "limit", 25, "items per page (1 to 100)")
	}
	switch command {
	case "show", "approve", "apply", "job", "job-events":
		flags.StringVar(&id, "id", "", "plan or job ID")
	case "rollback":
		flags.Int64Var(&runID, "run", 0, "source run ID")
		flags.StringVar(&id, "plan", "", "source plan ID")
	}
	switch command {
	case "compile", "plan", "approve", "apply", "rollback":
		flags.StringVar(&key, "request-id", "", "idempotency key to reuse when retrying this exact request")
	}
	switch command {
	case "compile":
		flags.Func("target", "device name or scope/name (repeat to select multiple devices)", func(value string) error {
			scope, name, scoped := strings.Cut(value, "/")
			if !scoped {
				scope, name = "", scope
			}
			if !intent.Name(name).Valid() || (scoped && !intent.Name(scope).Valid()) {
				return errors.New("expected a device name or scope/name")
			}
			targets = append(targets, api.DeviceRef{Name: intent.Name(name), Scope: intent.Name(scope)})
			return nil
		})
	case "apply":
		flags.StringVar(&approval, "approval", "", "approval ID for the exact plan")
	case "approve":
		flags.BoolVar(&highRisk, "allow-high-risk", false, "approve a high-risk plan explicitly")
	case "job":
		flags.BoolVar(&call.wait, "wait", false, "wait for the job to finish")
	}
	if command == "plan" || command == "rollback" {
		flags.Func("snapshot", "saved snapshot ID (repeat for multiple snapshots)", func(value string) error {
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil || id <= 0 {
				return errors.New("expected a positive snapshot ID")
			}
			snapshots = append(snapshots, id)
			return nil
		})
	}
	if command == "plan" {
		flags.BoolVar(&forApply, "for-apply", false, "request an executable plan for the enrolled workflow")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stdout, "Remote %s options\n", command)
			flags.SetOutput(stdout)
			flags.PrintDefaults()
		}
		return call, err
	}
	if flags.NArg() != 0 {
		return call, errors.New("unexpected positional arguments in remote mode")
	}
	for _, field := range []struct {
		flag    string
		value   string
		pattern *regexp.Regexp
	}{
		{"revision", revision, remoteRevision},
		{"id", id, remoteIDPattern(command)},
		{"plan", id, remoteDigest},
		{"request-id", key, remoteKey},
		{"approval", approval, remoteUUID},
	} {
		if flags.Lookup(field.flag) != nil && !field.pattern.MatchString(field.value) {
			return call, fmt.Errorf("provide a valid --%s", field.flag)
		}
	}
	if flags.Lookup("snapshot") != nil && (len(snapshots) == 0 || len(snapshots) > 64 ||
		((forApply || command == "rollback") && len(snapshots) != 1)) {
		return call, errors.New("provide saved --snapshot IDs, one for apply or recovery")
	}
	if flags.Lookup("limit") != nil {
		if limit < 1 || limit > 100 {
			return call, errors.New("--limit must be between 1 and 100")
		}
		call.query = url.Values{"limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			call.query.Set("cursor", cursor)
		}
	}
	if command == "health" || command == "ready" {
		return call, nil
	}
	if command == "drivers" || command == "workspaces" {
		call.route = command
		return call, nil
	}
	if !remoteUUID.MatchString(workspace) {
		return call, errors.New("select a workspace UUID with --workspace before the command")
	}
	path := "workspaces/" + workspace
	switch command {
	case "workspace":
		call.route = path
	case "devices":
		call.route = path + "/devices"
	case "show":
		call.route = path + "/plans/" + id
	case "job":
		call.route = path + "/jobs/" + id
	case "job-events":
		call.route = path + "/jobs/" + id + "/events"
	case "validate":
		call.post(path+"/validations", key, map[string]any{"revision": revision})
	case "compile":
		body := map[string]any{"revision": revision}
		if len(targets) > 0 {
			body["targets"] = targets
		}
		call.post(path+"/compilations", key, body)
	case "plan":
		mode := "preview"
		if forApply {
			mode = "for-apply"
		}
		call.post(path+"/plans", key, map[string]any{"revision": revision, "snapshotIds": snapshots, "mode": mode})
	case "approve":
		call.post(path+"/plans/"+id+"/approvals", key, map[string]any{"planId": id, "allowHighRisk": highRisk})
	case "apply":
		call.post(path+"/plans/"+id+"/applies", key, map[string]any{"planId": id, "approvalId": approval})
	case "rollback":
		if runID <= 0 {
			return call, errors.New("provide a positive --run ID")
		}
		call.post(path+"/runs/"+strconv.FormatInt(runID, 10)+"/recovery-plans",
			key, map[string]any{"planId": id, "revision": revision, "snapshotIds": snapshots})
	}
	return call, nil
}

func remoteIDPattern(command string) *regexp.Regexp {
	if command == "job" || command == "job-events" {
		return remoteUUID
	}
	return remoteDigest
}

func (c *remoteCall) post(route, key string, body any) {
	c.method, c.route, c.key, c.body = http.MethodPost, route, key, body
}

func (c remoteCall) run(ctx context.Context, client *api.Client) (json.RawMessage, int, error) {
	for {
		result, err := client.Request(ctx, c.method, c.route, c.query, c.key, c.body)
		delay := 2 * time.Second
		if err != nil {
			var rejection *api.RemoteError
			if !c.wait || !errors.As(err, &rejection) || rejection.Status != http.StatusTooManyRequests {
				return nil, remoteStatus(err), err
			}
			delay = max(delay, rejection.RetryAfter)
		} else if !c.wait {
			return result, exitSuccess, nil
		} else {
			var job struct {
				State state.JobState `json:"state"`
			}
			if err := json.Unmarshal(result, &job); err != nil {
				return nil, exitRemoteTransport, errors.New("server returned an invalid job")
			}
			switch job.State {
			case state.JobSucceeded:
				return result, exitSuccess, nil
			case state.JobNeedsIntervention:
				return result, exitApplyUnknown, nil
			case state.JobFailed, state.JobCanceled:
				return result, exitApplyFailed, nil
			case state.JobQueued, state.JobRunning, state.JobCancelRequested:
			default:
				return nil, exitRemoteTransport, errors.New("server returned an unknown job state")
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, exitRemoteTransport, errors.New("stopped waiting for the job. Inspect the same job ID to resume")
		}
	}
}

func remoteStatus(err error) int {
	var rejection *api.RemoteError
	if errors.As(err, &rejection) {
		switch rejection.Status {
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return exitUsage
		case http.StatusConflict, http.StatusPreconditionFailed:
			return exitConflict
		case http.StatusUnauthorized, http.StatusForbidden:
			return exitUnauthorized
		default:
			return exitFailure
		}
	}
	return exitRemoteTransport
}
