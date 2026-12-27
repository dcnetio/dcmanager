package command

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

const shutdownRecordPath = runCmdStateFilepath + ".shutdown"
const recoveryCooldown = time.Hour

type recoveryPause struct{ until time.Time }

func (p *recoveryPause) Error() string {
	return fmt.Sprintf("automatic upgrade paused until %s", p.until)
}

// Only a confirmed drain is resumable. This file never authorizes deleting
// a container or installing an image. Both require a fresh upgrade decision.
type shutdownRecord struct {
	Revision    string
	ID          string
	Started     string
	Boot        string
	Image       string
	Deadline    time.Time
	RetryAfter  time.Time
	Unconfirmed bool `json:",omitempty"`
}

func (r shutdownRecord) save(path string) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeLifecycleFile(path, string(raw))
}

func rememberDrain(path, revision string, t shutdownTicket) error {
	if t.legacy {
		return nil
	}
	return (shutdownRecord{Revision: revision, ID: t.id, Started: t.started, Boot: t.boot, Image: t.image, Deadline: t.deadline, Unconfirmed: t.unconfirmed}).save(path)
}

func rememberRecovery(path, revision string, now time.Time) error {
	return (shutdownRecord{Revision: revision, RetryAfter: now.Add(recoveryCooldown)}).save(path)
}

func loadDrain(path, revision string, now time.Time) (shutdownTicket, time.Time, error) {
	var t shutdownTicket
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return t, time.Time{}, nil
	}
	if err != nil {
		return t, time.Time{}, err
	}
	var r shutdownRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		return t, time.Time{}, fmt.Errorf("read shutdown record: %w", err)
	}
	if r.Revision != revision {
		return t, time.Time{}, nil
	}
	if !r.RetryAfter.IsZero() {
		if now.Before(r.RetryAfter) {
			return t, r.RetryAfter, nil
		}
		return t, time.Time{}, nil
	}
	if _, err := hex.DecodeString(r.Boot); err != nil || len(r.Boot) != 32 || r.ID == "" || r.Started == "" || r.Deadline.IsZero() != r.Unconfirmed {
		return t, time.Time{}, errors.New("invalid shutdown record, skipping automatic upgrade")
	}
	if r.Unconfirmed {
		return shutdownTicket{id: r.ID, started: r.Started, boot: r.Boot, image: r.Image, unconfirmed: true}, time.Time{}, nil
	}
	// Re-anchor timers to this process's monotonic clock. A clock rollback
	// must not turn a 15-minute drain into a multi-day wait.
	deadline := now.Add(min(r.Deadline.Sub(now), drainLimit))
	return shutdownTicket{id: r.ID, started: r.Started, boot: r.Boot, image: r.Image, deadline: deadline}, time.Time{}, nil
}

// Recover the old service first if a previous manager went away mid-upgrade.
// A ready instance has already closed its stores. Restart it without having
// to trust a stale upgrade target or wait for the full watchdog interval.
func (s shutdownClient) resume(ctx context.Context, docker storageDocker, t shutdownTicket) error {
	if t.unconfirmed {
		return errors.New("pending request has no shutdown confirmation")
	}
	before, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return err
	}
	if t.restarted(before) {
		return nil
	}
	if !t.sameInstance(before) || !before.State.Running || before.State.Restarting || before.State.Paused || before.State.Dead {
		return errors.New("dcstorage changed while resuming shutdown")
	}
	if !time.Now().Before(t.deadline.Add(restartGrace)) {
		return s.recoverExpired(ctx, docker, t)
	}
	st, err := s.status(ctx, "")
	if err != nil {
		return err
	}
	if st.Boot != t.boot || st.State != "ready" {
		return fmt.Errorf("dcstorage shutdown is not ready (%q)", st.State)
	}
	remaining := time.Until(t.deadline)
	if remaining <= 0 {
		return errDrainExpired
	}
	seconds := int((remaining + time.Second - 1) / time.Second)
	return restartOriginal(ctx, docker, t, container.StopOptions{Timeout: &seconds})
}

func restartOriginal(ctx context.Context, docker storageDocker, t shutdownTicket, opts container.StopOptions) error {
	current, err := docker.ContainerInspect(ctx, nodeContainerName)
	if err != nil {
		return err
	}
	if t.restarted(current) {
		return nil
	}
	if !t.sameInstance(current) || !current.State.Running || current.State.Restarting || current.State.Paused || current.State.Dead {
		return errors.New("dcstorage changed before restart")
	}
	restartErr := docker.ContainerRestart(ctx, t.id, opts)
	after, err := docker.ContainerInspect(ctx, t.id)
	if err != nil {
		return errors.Join(restartErr, err)
	}
	if !t.restarted(after) {
		return errors.Join(restartErr, errors.New("dcstorage restart not confirmed"))
	}
	return nil
}

// A pending POST may never have reached the node. Only a read from the
// same boot can promote the record, and an unreachable node never can.
func (s shutdownClient) confirmPending(ctx context.Context, path, revision string, t shutdownTicket) (shutdownTicket, error) {
	st, err := s.status(ctx, "")
	if err != nil {
		return t, err
	}
	if st.Boot == t.boot && st.State == "running" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return t, err
		}
		return t, errors.New("shutdown request was not accepted; leaving running node alone")
	}
	confirmed, err := t.confirm(st)
	if err != nil {
		return t, err
	}
	return confirmed, rememberDrain(path, revision, confirmed)
}

// Never retain the lifecycle lock across polling. Recheck the original
// intent under the lock immediately before touching Docker.
func resumeStorageShutdown(revision string, t shutdownTicket) error {
	docker, err := client.NewClientWithOpts(client.FromEnv)
	if err != nil {
		return err
	}
	defer docker.Close()
	s := localShutdownClient()
	defer s.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	before, err := docker.ContainerInspect(ctx, nodeContainerName)
	cancel()
	if err != nil {
		return err
	}
	if before.ContainerJSONBase != nil && before.ID != "" && before.ID != t.id {
		// A different container may have completed an interrupted upgrade.
		// Do not act on it using the old ticket.
		return upgradeTransition(revision, func() error {
			return errors.Join(&recoveryPause{time.Now().Add(recoveryCooldown)}, rememberRecovery(shutdownRecordPath, revision, time.Now()))
		})
	}
	if t.unconfirmed {
		if t.restarted(before) {
			return upgradeTransition(revision, func() error {
				return errors.Join(errDrainRecovered, rememberRecovery(shutdownRecordPath, revision, time.Now()))
			})
		}
		if !t.sameInstance(before) {
			return errors.New("pending shutdown instance changed")
		}
		if err := upgradeTransition(revision, func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var e error
			t, e = s.confirmPending(ctx, shutdownRecordPath, revision, t)
			return e
		}); err != nil {
			return err
		}
	}
	if t.sameInstance(before) {
		if !before.State.Running || before.State.Paused || before.State.Dead || before.State.Restarting {
			return errors.New("original storage instance is no longer active")
		}
		err = s.wait(context.Background(), t)
		if errors.Is(err, errDrainExpired) {
			// After manager restart the persisted deadline may already have
			// elapsed. If the same managed process is still in network teardown,
			// storage sync has completed and the ordinary 15-minute recovery
			// delay must not make it wait again.
			probe, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			confirmed, probeErr := s.networkStageConfirmed(probe, t)
			cancel()
			if probeErr == nil && confirmed {
				err = errNetworkStalled
			} else {
				time.Sleep(time.Until(t.deadline.Add(restartGrace)))
			}
		} else if err != nil && !errors.Is(err, errNetworkStalled) {
			// Never reinterpret an invalid status transition as permission to restart.
			return err
		}
	}
	return upgradeTransition(revision, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), recoveryTimeout)
		defer cancel()
		if errors.Is(err, errNetworkStalled) {
			if err := s.recoverNetworkStall(ctx, docker, t); err != nil {
				return err
			}
			return errors.Join(errDrainRecovered, rememberRecovery(shutdownRecordPath, revision, time.Now()))
		}
		if err := s.resume(ctx, docker, t); err != nil {
			return err
		}
		return errors.Join(errDrainRecovered, rememberRecovery(shutdownRecordPath, revision, time.Now()))
	})
}
