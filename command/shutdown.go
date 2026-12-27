package command

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	goversion "github.com/hashicorp/go-version"
)

const (
	// Bound the whole managed storage drain. If dcstorage has not reported
	// ready by this deadline, the upgrade path force-replaces the confirmed
	// original container so a stuck shutdown cannot block updates indefinitely.
	drainLimit       = 2 * time.Minute
	legacyDrainLimit = 15 * time.Minute
	// Once shutdown reaches network, writes have drained and storage has been
	// synced. A stuck network teardown can therefore be recovered promptly.
	networkStallLimit = 2 * time.Minute
	// A ready process has already closed its stores, so Docker only needs a
	// short window to reap the process itself.
	readyStopTimeout = 5 * time.Second
	// Let unless-stopped handle a process that just exited on its own.
	restartGrace    = 5 * time.Second
	recoveryTimeout = 45 * time.Second
)

var (
	errDrainExpired      = errors.New("dcstorage upgrade shutdown exceeded 2 minutes")
	errDrainRecovered    = errors.New("original dcstorage container restarted after interrupted upgrade")
	errStatusUnavailable = errors.New("shutdown endpoint unavailable")
	errNetworkStalled    = errors.New("dcstorage network shutdown stalled")
)

type storageDocker interface {
	ContainerRestart(context.Context, string, container.StopOptions) error
	ContainerStart(context.Context, string, types.ContainerStartOptions) error
	ContainerInspect(context.Context, string) (types.ContainerJSON, error)
	ContainerStop(context.Context, string, container.StopOptions) error
	ContainerRemove(context.Context, string, types.ContainerRemoveOptions) error
}
type shutdownStatus struct {
	Boot        string `json:"boot"`
	State       string `json:"state"`
	Stage       string `json:"stage"`
	ElapsedMS   int64  `json:"elapsed_ms"`
	RemainingMS *int64 `json:"remaining_ms"`
	Managed     *bool  `json:"managed"`
}
type shutdownClient struct {
	server, dir  string
	poll         time.Duration
	http         *http.Client
	beforePost   func(shutdownTicket) error
	networkStall time.Duration
}

var errLegacyShutdown = errors.New("shutdown endpoint not registered")

func (s shutdownClient) request(ctx context.Context, method, path, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.server+path, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("X-DC-Drain", token)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, errors.Join(errStatusUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 && path == "/shutdown/v1" && method == http.MethodGet {
		return nil, errLegacyShutdown
	}
	if resp.StatusCode >= 500 && resp.StatusCode < 600 {
		return nil, fmt.Errorf("%w: HTTP %d", errStatusUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("dcstorage shutdown HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if len(data) > 4096 {
		return nil, errors.New("invalid shutdown response size")
	}
	return data, err
}
func (s shutdownClient) status(ctx context.Context, token string) (shutdownStatus, error) {
	var st shutdownStatus
	method := http.MethodGet
	if token != "" {
		method = http.MethodPost
	}
	raw, err := s.request(ctx, method, "/shutdown/v1", token)
	if err != nil {
		return st, err
	}
	if err = json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if _, err := hex.DecodeString(st.Boot); err != nil || len(st.Boot) != 32 {
		return st, errors.New("invalid dcstorage boot ID")
	}
	if st.Managed != nil && !*st.Managed && st.State != "running" {
		return st, errors.New("manual dcstorage shutdown cannot be claimed by an upgrade")
	}
	if st.ElapsedMS < 0 {
		return st, errors.New("invalid shutdown elapsed time")
	}
	if st.RemainingMS != nil {
		// A storage release may use a shorter watchdog than the manager max.
		// Accept a nonnegative remaining time within that bound, then use the
		// reported deadline when supervising this drain.
		left := max(int64(0), drainLimit.Milliseconds()-st.ElapsedMS)
		if *st.RemainingMS < 0 || *st.RemainingMS > left {
			return st, errors.New("inconsistent shutdown timer")
		}
	}
	return st, nil
}

// The one-time proof is visible through the existing shared etc mount.
// Its contents bind this request to the running storage process.
func (s shutdownClient) prepare(ctx context.Context, boot string) (shutdownStatus, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	token := hex.EncodeToString(nonce[:])
	path := filepath.Join(s.dir, ".dcstorage-drain-"+token)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return shutdownStatus{}, err
	}
	defer os.Remove(path)
	_, err = f.WriteString(boot)
	if e := errors.Join(err, f.Close()); e != nil {
		return shutdownStatus{}, e
	}
	return s.status(ctx, token)
}

type shutdownTicket struct {
	id, started, boot string
	image             string
	legacy            bool
	unconfirmed       bool
	deadline          time.Time
}

func legacyShutdownVersion(v string) bool {
	version, err := goversion.NewVersion(v)
	return err == nil && version.String() == v && strings.HasPrefix(v, "0.1.") &&
		!version.GreaterThan(goversion.Must(goversion.NewVersion("0.1.278")))
}

func (s shutdownClient) begin(ctx context.Context, docker storageDocker, currentVersion string) (shutdownTicket, error) {
	var ticket shutdownTicket
	before, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return ticket, err
	}
	if before.ContainerJSONBase == nil || before.ID == "" || before.State == nil || !before.State.Running || before.State.StartedAt == "" {
		return ticket, errors.New("dcstorage not running before upgrade")
	}
	ticket.id, ticket.started = before.ID, before.State.StartedAt
	if before.Config != nil {
		ticket.image = before.Config.Image
	}
	first, err := s.status(ctx, "")
	if errors.Is(err, errLegacyShutdown) {
		// A transport error, an unknown release or a different instance cannot
		// opt a new node into the one-time legacy migration.
		raw, e := s.request(ctx, http.MethodGet, "/version", "")
		if e != nil {
			return ticket, e
		}
		_, v, ok := strings.Cut(string(raw), "@")
		if !ok || v != currentVersion || !legacyShutdownVersion(v) {
			return ticket, err
		}
		log.Warnf("legacy dcstorage %s has no shutdown handshake, allowing 15m for SIGTERM", v)
		ticket.legacy = true
		return ticket, nil
	}
	if err != nil {
		return ticket, err
	}
	ticket.boot = first.Boot
	switch first.State {
	case "running":
		// A manager crash can lose both the POST response and the follow-up
		// GET. Persist an intent first. It cannot authorize force or removal.
		if s.beforePost != nil {
			pending := ticket
			pending.unconfirmed = true
			if err := s.beforePost(pending); err != nil {
				return ticket, fmt.Errorf("save pending shutdown before POST: %w", err)
			}
		}
		log.Info("dcstorage upgrade preparation complete, requesting shutdown")
		ack, err := s.prepare(ctx, first.Boot)
		if err != nil {
			// A lost POST response can leave an already draining process behind.
			observed, probeErr := s.status(ctx, "")
			if probeErr != nil || observed.State == "running" {
				return ticket, fmt.Errorf("prepare dcstorage shutdown: %w", err)
			}
			ack = observed
		}
		if ack.Boot != first.Boot || (ack.State != "draining" && ack.State != "ready" && ack.State != "failed") {
			return ticket, fmt.Errorf("unexpected dcstorage shutdown acknowledgement %q", ack.State)
		}
		first = ack
	case "ready", "draining", "failed":
	default:
		return ticket, fmt.Errorf("dcstorage shutdown state %q stage %q", first.State, first.Stage)
	}
	// A resumed drain keeps the time already spent by this boot. Count
	// only after positive acknowledgement, never from image preparation.
	return ticket.confirm(first)
}

func (ticket shutdownTicket) confirm(first shutdownStatus) (shutdownTicket, error) {
	if first.Boot != ticket.boot || (first.State != "draining" && first.State != "ready" && first.State != "failed") {
		return ticket, errors.New("no matching shutdown acknowledgement")
	}
	if first.ElapsedMS < 0 {
		return ticket, errors.New("negative shutdown duration")
	}
	ticket.unconfirmed = false
	// The manager owns the two-minute upgrade deadline. The node may advertise
	// a shorter local watchdog, but that must not shorten the total upgrade
	// window or trigger an early rollback to the old image.
	remaining := drainLimit - time.Duration(min(first.ElapsedMS, drainLimit.Milliseconds()))*time.Millisecond
	ticket.deadline = time.Now().Add(remaining)
	return ticket, nil
}

func (s shutdownClient) wait(ctx context.Context, ticket shutdownTicket) error {
	if ticket.legacy {
		return nil
	}
	ctx, cancel := context.WithDeadlineCause(ctx, ticket.deadline, errDrainExpired)
	defer cancel()
	log.Infof("waiting for dcstorage to finish pending writes, remaining %s", time.Until(ticket.deadline).Round(time.Second))
	timer := time.NewTicker(s.poll)
	defer timer.Stop()
	lastStage := ""
	var networkSince time.Time
	failed, warned := false, false
	var nextWarning time.Time
	firstPoll := true
	for {
		if firstPoll {
			firstPoll = false
		} else {
			select {
			case <-ctx.Done():
				return fmt.Errorf("dcstorage shutdown unconfirmed: %w", context.Cause(ctx))
			case <-timer.C:
			}
		}
		if !warned && time.Until(ticket.deadline) <= 3*time.Minute {
			warned = true
			log.Warnf("dcstorage shutdown has at most 3 minutes left, last stage %q", lastStage)
		}
		st, err := s.status(ctx, "")
		if err != nil {
			if errors.Is(err, errLegacyShutdown) {
				return err
			}
			if time.Now().After(nextWarning) {
				log.Warnf("dcstorage shutdown status unavailable: %v", err)
				nextWarning = time.Now().Add(30 * time.Second)
			}
			continue
		}
		if st.Boot != ticket.boot {
			return errors.New("dcstorage restarted during drain")
		}
		if st.Stage != lastStage {
			lastStage = st.Stage
			log.Infof("dcstorage shutdown stage %q", st.Stage)
			if st.State == "draining" && st.Stage == "network" {
				networkSince = time.Now()
			} else {
				networkSince = time.Time{}
			}
		}
		switch st.State {
		case "ready":
			if failed {
				return errors.New("dcstorage failure cannot become ready")
			}
			return nil
		case "draining":
			if st.Stage == "network" {
				if networkSince.IsZero() {
					networkSince = time.Now()
				}
				limit := s.networkStall
				if limit <= 0 {
					limit = networkStallLimit
				}
				if time.Since(networkSince) >= limit {
					return fmt.Errorf("%w for %s", errNetworkStalled, time.Since(networkSince).Round(time.Second))
				}
			} else {
				networkSince = time.Time{}
			}
		case "failed":
			networkSince = time.Time{}
			if !failed {
				log.Warnf("dcstorage shutdown failed at %q, awaiting restart deadline", st.Stage)
			}
			failed = true
		default:
			return fmt.Errorf("dcstorage shutdown state %q stage %q", st.State, st.Stage)
		}
	}
}

func (t shutdownTicket) sameInstance(info types.ContainerJSON) bool {
	return info.ContainerJSONBase != nil && info.ID == t.id && info.State != nil && info.State.StartedAt == t.started
}

func (t shutdownTicket) restarted(info types.ContainerJSON) bool {
	return info.ContainerJSONBase != nil && info.ID == t.id && info.State != nil && info.State.StartedAt != "" && info.State.StartedAt != t.started && info.State.Running && !info.State.Restarting && !info.State.Paused && !info.State.Dead
}

// Called only under the original start intent's lifecycle lock. Never remove
// the old container or promote an unconfirmed drain to a successful upgrade.
func (s shutdownClient) recoverExpired(ctx context.Context, docker storageDocker, t shutdownTicket) error {
	if t.unconfirmed || t.legacy || t.boot == "" || t.deadline.IsZero() || time.Now().Before(t.deadline.Add(restartGrace)) {
		return errors.New("no expired managed shutdown")
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	st, probeErr := s.status(probe, "")
	cancel()
	// An unresponsive endpoint is expected on a wedged node. Require the
	// same Docker process even when HTTP is unavailable.
	current, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return err
	}
	if t.restarted(current) {
		return nil
	}
	// A malformed response, access denial or a different protocol is not
	// evidence of a hung process. After manager restart the on-disk deadline
	// uses wall time; a live node's monotonic clock can veto premature force.
	if probeErr != nil && !errors.Is(probeErr, errStatusUnavailable) {
		return probeErr
	}
	if probeErr == nil && (st.Boot != t.boot || (st.State != "draining" && st.State != "ready" && st.State != "failed") || (st.RemainingMS != nil && *st.RemainingMS != 0)) {
		return errors.New("dcstorage process or shutdown state changed; skipped restart")
	}
	if !t.sameInstance(current) || !current.State.Running || current.State.Restarting || current.State.Paused || current.State.Dead {
		return errors.New("dcstorage already restarted or no longer running; skipped restart")
	}
	log.Warnf("dcstorage shutdown timed out, restarting original container %s", t.id)
	zero := 0
	return restartOriginal(ctx, docker, t, container.StopOptions{Timeout: &zero})
}

// Recover only when the live process still reports the same confirmed drain
// in the network stage. This stage follows the write drain and datastore sync.
func (s shutdownClient) networkStageConfirmed(ctx context.Context, t shutdownTicket) (bool, error) {
	if t.unconfirmed || t.legacy || t.boot == "" || t.id == "" || t.started == "" {
		return false, errors.New("unconfirmed shutdown cannot recover a network stall")
	}
	st, err := s.status(ctx, "")
	if err != nil {
		return false, fmt.Errorf("recheck stalled dcstorage shutdown: %w", err)
	}
	if st.Boot != t.boot || st.State != "draining" || st.Stage != "network" {
		return false, nil
	}
	return true, nil
}

func (s shutdownClient) recoverNetworkStall(ctx context.Context, docker storageDocker, t shutdownTicket) error {
	confirmed, err := s.networkStageConfirmed(ctx, t)
	if err != nil {
		return err
	}
	if !confirmed {
		return errors.New("dcstorage shutdown changed during network recovery")
	}
	current, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return err
	}
	if t.restarted(current) {
		return nil
	}
	if !t.sameInstance(current) || !current.State.Running || current.State.Restarting || current.State.Paused || current.State.Dead {
		return errors.New("dcstorage instance changed during network recovery")
	}
	log.Warnf("dcstorage shutdown stalled in network after storage sync, restarting original container %s", t.id)
	zero := 0
	return restartOriginal(ctx, docker, t, container.StopOptions{Timeout: &zero})
}

func (s shutdownClient) replaceStopped(ctx context.Context, docker storageDocker, ticket shutdownTicket) error {
	if ticket.unconfirmed {
		return errors.New("unconfirmed shutdown cannot replace container")
	}
	ready := false
	if !ticket.legacy {
		st, err := s.status(ctx, "")
		if err != nil {
			return err
		}
		if st.State != "ready" || st.Boot != ticket.boot {
			return errors.New("dcstorage readiness changed before stop")
		}
		ready = true
	}
	current, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return err
	}
	if !ticket.sameInstance(current) || !current.State.Running || current.State.Restarting || current.State.Paused {
		return errors.New("dcstorage instance changed during shutdown")
	}
	// A legacy stop gets the whole budget. A ready process only gets
	// what is left, even if SIGTERM never reaches its entrypoint.
	budget := drainLimit
	if ticket.legacy {
		budget = legacyDrainLimit
	}
	if !ticket.legacy {
		budget = time.Until(ticket.deadline)
		if budget <= 0 {
			return errDrainExpired
		}
	}
	seconds := int((budget + time.Second - 1) / time.Second)
	if ready && seconds > int(readyStopTimeout/time.Second) {
		seconds = int(readyStopTimeout / time.Second)
	}
	stopCtx, cancel := context.WithTimeout(ctx, budget+recoveryTimeout)
	defer cancel()
	started := time.Now()
	stopErr := docker.ContainerStop(stopCtx, ticket.id, container.StopOptions{Timeout: &seconds})
	stopped, err := docker.ContainerInspect(ctx, ticket.id)
	if err != nil {
		return errors.Join(stopErr, err)
	}
	if !ticket.sameInstance(stopped) || stopped.State.Running || stopped.State.Status != "exited" || stopped.State.OOMKilled {
		return errors.Join(stopErr, errors.New("dcstorage did not confirm a clean container stop"))
	}
	// Docker Stop suppresses the restart policy. Explicitly start the old
	// container when Docker killed it or the local watchdog won the race.
	code := stopped.State.ExitCode
	if (code == 137 && time.Since(started) >= budget) || (code == 75 && !ticket.legacy) {
		return ticket.restoreStopped(ctx, docker, code, errors.Join(errDrainExpired, stopErr))
	}
	if code != 0 && !(ticket.legacy && code == 1) {
		return errors.Join(stopErr, fmt.Errorf("unclean dcstorage stop, exit code %d", code))
	}
	if stopErr != nil {
		return ticket.restoreStopped(ctx, docker, code, stopErr)
	}
	if err := docker.ContainerRemove(ctx, ticket.id, types.ContainerRemoveOptions{}); err != nil {
		return ticket.restoreStopped(ctx, docker, code, err)
	}
	return nil
}

// Once the confirmed drain deadline expires, replace only the same Docker
// container that was inspected before the authenticated shutdown request.
// Matching its configured image also allows recovery when Docker's restart
// policy restarted that same old container during the drain.
func (s shutdownClient) forceReplaceExpired(ctx context.Context, docker storageDocker, ticket shutdownTicket) error {
	if ticket.unconfirmed || ticket.legacy || ticket.boot == "" || ticket.id == "" || ticket.image == "" || time.Now().Before(ticket.deadline) {
		return errors.New("no expired confirmed storage upgrade")
	}
	info, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return err
	}
	if info.ContainerJSONBase == nil || info.ID != ticket.id || info.State == nil || info.Config == nil || info.Config.Image != ticket.image || info.State.Paused || info.State.Dead || info.State.Restarting {
		return errors.New("dcstorage container changed before forced upgrade")
	}
	if info.State.Running {
		zero := 0
		stopErr := docker.ContainerStop(ctx, ticket.id, container.StopOptions{Timeout: &zero})
		info, err = docker.ContainerInspect(ctx, nodeContainerName)
		if err != nil {
			return errors.Join(stopErr, err)
		}
		if info.ContainerJSONBase == nil || info.ID != ticket.id || info.State == nil || info.State.Running || info.State.Status != "exited" || info.State.OOMKilled {
			return errors.Join(stopErr, errors.New("forced dcstorage stop was not confirmed"))
		}
	}
	if info.State.Status != "exited" || info.State.OOMKilled {
		return errors.New("dcstorage is not safely removable after forced stop")
	}
	log.Warnf("dcstorage drain exceeded %s, force-replacing confirmed old container %s", drainLimit, ticket.id)
	if err := docker.ContainerRemove(ctx, ticket.id, types.ContainerRemoveOptions{}); err != nil {
		return err
	}
	return nil
}

// A lost Docker response does not prove that the container is still there.
// Restore only the stopped instance that was observed under the lifecycle
// lock. Never create a second container or remove a replacement on error.
func (t shutdownTicket) restoreStopped(ctx context.Context, docker storageDocker, exit int, cause error) error {
	ctx, cancel := context.WithTimeout(ctx, recoveryTimeout)
	defer cancel()
	info, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return errors.Join(cause, err)
	}
	if t.restarted(info) {
		return errors.Join(cause, errDrainRecovered)
	}
	if !t.sameInstance(info) || info.State.Status != "exited" || info.State.Running || info.State.Dead || info.State.Restarting || info.State.OOMKilled || info.State.ExitCode != exit {
		return errors.Join(cause, errors.New("original stopped instance changed; skipped recovery"))
	}
	startErr := docker.ContainerStart(ctx, t.id, types.ContainerStartOptions{})
	after, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil || !t.restarted(after) {
		return errors.Join(cause, startErr, err, errors.New("original dcstorage startup unconfirmed"))
	}
	return errors.Join(cause, errDrainRecovered)
}

func localShutdownClient() shutdownClient {
	httpClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	return shutdownClient{server: fmt.Sprintf("http://%s:%d", serverhost, dcStorageListenPort), dir: filepath.Dir(dcstorageConfigPath), poll: 250 * time.Millisecond, http: httpClient}
}

// The lifecycle lock protects both transitions. Release it while waiting
// for writes, then revalidate intent, image, process and container.
func (s shutdownClient) stopForStorageUpgrade(version, revision string, update *stagedImage) error {
	transition := func(action func() error) error {
		return upgradeTransition(revision, func() error {
			if err := update.validateReady(); err != nil {
				return err
			}
			if err := checkUpgradeDependencies(); err != nil {
				return err
			}
			return action()
		})
	}
	docker, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return err
	}
	defer docker.Close()
	s.beforePost = func(pending shutdownTicket) error {
		return rememberDrain(shutdownRecordPath, revision, pending)
	}
	var ticket shutdownTicket
	if err = transition(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var e error
		ticket, e = s.begin(ctx, docker, version)
		if e == nil {
			if err := rememberDrain(shutdownRecordPath, revision, ticket); err != nil {
				// Admission is already closed. Continue supervising this boot even
				// when the local filesystem cannot save the crash recovery record.
				log.Errorf("persist dcstorage shutdown: %v", err)
			}
		}
		return e
	}); err != nil {
		return err
	}
	if err = s.wait(context.Background(), ticket); err == nil {
		err = transition(func() error {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), drainLimit+2*recoveryTimeout)
			defer stopCancel()
			if e := s.replaceStopped(stopCtx, docker, ticket); e != nil {
				if errors.Is(e, errDrainRecovered) {
					e = errors.Join(e, rememberRecovery(shutdownRecordPath, revision, time.Now()))
				}
				return fmt.Errorf("dcstorage shutdown before upgrade: %w", e)
			}
			if e := update.activate(update.publishRunningConfig, startPreparedStorageLocked); e != nil {
				if errors.Is(e, errDrainRecovered) {
					return errors.Join(e, rememberRecovery(shutdownRecordPath, revision, time.Now()))
				}
				return e
			}
			if err := os.Remove(shutdownRecordPath); err != nil && !os.IsNotExist(err) {
				log.Warnf("clear completed shutdown: %v", err)
			}
			return nil
		})
	}
	if !ticket.legacy && errors.Is(err, errDrainExpired) && !errors.Is(err, errDrainRecovered) {
		forceErr := upgradeTransition(revision, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), recoveryTimeout)
			defer cancel()
			if e := s.forceReplaceExpired(ctx, docker, ticket); e != nil {
				return e
			}
			return update.activate(update.publishRunningConfig, startPreparedStorageLocked)
		})
		return errors.Join(err, forceErr)
	}
	if !ticket.legacy && errors.Is(err, errNetworkStalled) && !errors.Is(err, errDrainRecovered) {
		// No target-image dependency for recovering the original instance.
		if errors.Is(err, errDrainExpired) {
			time.Sleep(time.Until(ticket.deadline.Add(restartGrace)))
		}
		recoveryErr := upgradeTransition(revision, func() error {
			recoveryCtx, stop := context.WithTimeout(context.Background(), recoveryTimeout)
			defer stop()
			var recoverErr error
			if errors.Is(err, errNetworkStalled) {
				recoverErr = s.recoverNetworkStall(recoveryCtx, docker, ticket)
			} else {
				recoverErr = s.recoverExpired(recoveryCtx, docker, ticket)
			}
			if recoverErr != nil {
				return recoverErr
			}
			return errors.Join(errDrainRecovered, rememberRecovery(shutdownRecordPath, revision, time.Now()))
		})
		return errors.Join(err, recoveryErr)
	}
	return err
}
