package command

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/dcnetio/dc/config"
	"gopkg.in/yaml.v2"
)

// Write and verify the whole update before interrupting service. Until the
// rename, the original image remains the durable startup choice.
type stagedImage struct {
	path, temp     string
	previous, next config.DcManageConfig
}

func stageImage(path string, previous config.DcManageConfig, image string) (*stagedImage, error) {
	if err := validateManagerConfigSnapshot(path, &previous); err != nil {
		return nil, err
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("manager configuration is not a regular file")
	}
	u := &stagedImage{path: target, previous: previous, next: previous}
	u.next.NodeImage = image
	raw, err := yaml.Marshal(&u.next)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".dcmanager-image-*")
	if err != nil {
		return nil, err
	}
	u.temp = f.Name()
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		err = f.Chown(int(stat.Uid), int(stat.Gid))
	}
	if err == nil {
		err = f.Chmod(info.Mode().Perm())
	}
	if err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = u.validate()
	}
	if err != nil {
		u.discard()
		return nil, err
	}
	return u, nil
}

func (u *stagedImage) discard() {
	if u.temp != "" {
		_ = os.Remove(u.temp)
	}
}

func (u *stagedImage) validateReady() error {
	if err := checkUpgradeImage(u.next.NodeImage); err != nil {
		return err
	}
	return u.validate()
}

func (u *stagedImage) validate() error {
	if err := validateManagerConfigSnapshot(u.path, &u.previous); err != nil {
		return err
	}
	return validateManagerConfigSnapshot(u.temp, &u.next)
}
func (u *stagedImage) publish() error {
	if err := u.validate(); err != nil {
		return err
	}
	if err := os.Rename(u.temp, u.path); err != nil {
		return err
	}
	u.temp = ""
	return nil
}

// Failure before publication permits restarting the previous image. Once
// startup has been attempted the new version may have written to the stores.
func (u *stagedImage) activate(publish func() error, start func(string) error) error {
	if err := publish(); err != nil {
		if check := validateManagerConfigSnapshot(u.path, &u.previous); check != nil {
			return errors.Join(err, check)
		}
		if restartErr := start(u.previous.NodeImage); restartErr != nil {
			return errors.Join(err, fmt.Errorf("restore original image: %w", restartErr))
		}
		return errors.Join(errDrainRecovered, err)
	}
	return start(u.next.NodeImage)
}
