package bridge

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
)

type configEdit struct {
	data         []byte
	saveOriginal bool
}

var configEditMu sync.Mutex
var errConfigChanged = errors.New("client configuration changed during update")

func sameSnapshot(a, b []byte) bool { return (a == nil) == (b == nil) && bytes.Equal(a, b) }

// Serialize our writers, and rebase on external edits detected after staging.
// Other programs don't share the lock; the final check and rename are separate OS operations.
func editClientConfig(path string, restoring bool, plan func(live, backup []byte) (configEdit, error)) error {
	configEditMu.Lock()
	defer configEditMu.Unlock()
	backup, err := readOptional(path + ".bak")
	if err != nil {
		return err
	}
	validate := func(data []byte) error {
		if filepath.Ext(path) == ".toml" {
			if err := validateCodexTOML(data); err != nil {
				return fmt.Errorf("invalid TOML configuration: %s: %w", path, err)
			}
		}
		return nil
	}
	for range 4 {
		live, err := readOptional(path)
		if err != nil {
			return err
		}
		if err = validate(live); err != nil {
			return err
		}
		if (restoring || live == nil || (filepath.Ext(path) == ".toml" && managedConfig(string(live)))) && backup != nil {
			if err = validate(backup); err != nil {
				return err
			}
		}
		edit, err := plan(live, backup)
		if err != nil {
			return err
		}
		if err = validate(edit.data); err != nil {
			return err
		}
		check := func() error {
			current, err := readOptional(path)
			if err != nil {
				return err
			}
			if !sameSnapshot(current, live) {
				return errConfigChanged
			}
			return nil
		}
		publish := func() error {
			if err := check(); err != nil {
				return err
			}
			if edit.saveOriginal && !sameSnapshot(live, backup) {
				if err := writeAtomic(path+".bak", live); err != nil {
					return err
				}
				backup = live
				return check()
			}
			return nil
		}
		if sameSnapshot(live, edit.data) {
			err = publish()
		} else {
			err = writeAtomicChecked(path, edit.data, publish)
		}
		if errors.Is(err, errConfigChanged) {
			continue
		}
		if err != nil {
			return err
		}
		if restoring {
			return removeOptional(path + ".bak")
		}
		return nil
	}
	return fmt.Errorf("%s: %w", path, errConfigChanged)
}
