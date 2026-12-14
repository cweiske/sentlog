package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nxadm/tail"
)

// System-wide state directory, used when it is writable (usually as root)
const systemStateDir = "/var/lib/sentlog"

// How often the state files are written while following files
const stateSaveInterval = 5 * time.Second

// FileState is the content of a state file
type FileState struct {
	Path   string
	Offset int64
	Inode  uint64
}

// StateTracker keeps the current read position of one log file
// and writes it to its state file.
type StateTracker struct {
	mu        sync.Mutex
	stateFile string
	state     FileState
	dirty     bool
}

var (
	trackersMutex sync.Mutex
	trackers      []*StateTracker

	defaultStateDirOnce sync.Once
	defaultStateDir     string
	defaultStateDirErr  error
)

// stateFileName returns the name of the state file for the given absolute
// log file path: "offset" + path with all "/" replaced by "."
func stateFileName(absFilePath string) string {
	return "offset" + strings.ReplaceAll(filepath.ToSlash(absFilePath), "/", ".")
}

// isWritableDir creates the directory if needed and checks that
// we are able to create files in it.
func isWritableDir(dir string, perm os.FileMode) bool {
	if err := os.MkdirAll(dir, perm); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// userStateDir returns $XDG_STATE_HOME/sentlog, with a fallback
// to ~/.local/state/sentlog
func userStateDir() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "sentlog"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "sentlog"), nil
}

// getDefaultStateDir determines the directory for state files:
// /var/lib/sentlog if writable, the user's state directory otherwise.
func getDefaultStateDir() (string, error) {
	defaultStateDirOnce.Do(func() {
		if isWritableDir(systemStateDir, 0755) {
			defaultStateDir = systemStateDir
			return
		}

		dir, err := userStateDir()
		if err != nil {
			defaultStateDirErr = fmt.Errorf("cannot determine state directory: %w", err)
			return
		}
		if !isWritableDir(dir, 0700) {
			defaultStateDirErr = fmt.Errorf("state directory \"%s\" is not writable", dir)
			return
		}
		defaultStateDir = dir
	})
	return defaultStateDir, defaultStateDirErr
}

// getStateFilePath returns the configured state file path,
// or the default one in the default state directory.
func getStateFilePath(fileInput *FileInputConfig, absFilePath string) (string, error) {
	if fileInput.StateFile != "" {
		return fileInput.StateFile, nil
	}
	dir, err := getDefaultStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, stateFileName(absFilePath)), nil
}

// ReadStateFile parses a state file.
// Format: full path + "\n" + offset bytes + "\n" + inode
func ReadStateFile(filename string) (*FileState, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	lines := []string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() && len(lines) < 3 {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(lines) < 3 {
		return nil, fmt.Errorf("invalid state file \"%s\": expected 3 lines", filename)
	}

	offset, err := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64)
	if err != nil || offset < 0 {
		return nil, fmt.Errorf("invalid offset in state file \"%s\"", filename)
	}
	inode, err := strconv.ParseUint(strings.TrimSpace(lines[2]), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid inode in state file \"%s\"", filename)
	}

	return &FileState{Path: lines[0], Offset: offset, Inode: inode}, nil
}

// WriteStateFile writes the state atomically (temporary file + rename)
func WriteStateFile(filename string, state FileState) error {
	dir := filepath.Dir(filename)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, filepath.Base(filename)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()

	content := fmt.Sprintf("%s\n%d\n%d\n", state.Path, state.Offset, state.Inode)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filename); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// resumeSeekInfo decides where to continue reading, based on a stored state.
// Returns false when the state cannot be used.
func resumeSeekInfo(state *FileState, absFilePath string, inode uint64, size int64) (tail.SeekInfo, bool) {
	if state == nil || state.Path != absFilePath {
		return tail.SeekInfo{}, false
	}
	if state.Inode != inode {
		// File has been rotated: read the new file from the start
		log.Printf("Inode of \"%s\" changed, reading from the beginning", absFilePath)
		return tail.SeekInfo{Offset: 0, Whence: io.SeekStart}, true
	}
	if state.Offset > size {
		// File has been truncated
		log.Printf("\"%s\" is smaller than the stored offset, reading from the beginning", absFilePath)
		return tail.SeekInfo{Offset: 0, Whence: io.SeekStart}, true
	}
	log.Printf("Resuming \"%s\" at offset %d", absFilePath, state.Offset)
	return tail.SeekInfo{Offset: state.Offset, Whence: io.SeekStart}, true
}

// loadState reads the state file of a log file. A missing state file is not an error.
func loadState(stateFile string, absFilePath string) *FileState {
	state, err := ReadStateFile(stateFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("Ignoring state file: %v", err)
		}
		return nil
	}
	if state.Path != absFilePath {
		log.Printf("Ignoring state file \"%s\": it belongs to \"%s\"", stateFile, state.Path)
		return nil
	}
	return state
}

// NewStateTracker creates a tracker and registers it for regular saving
func NewStateTracker(stateFile string, state FileState) *StateTracker {
	t := &StateTracker{stateFile: stateFile, state: state, dirty: true}
	trackersMutex.Lock()
	trackers = append(trackers, t)
	trackersMutex.Unlock()
	return t
}

// Update stores a new read position
func (t *StateTracker) Update(offset int64, inode uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.Offset != offset || t.state.Inode != inode {
		t.state.Offset = offset
		t.state.Inode = inode
		t.dirty = true
	}
}

// Save writes the state file if the position changed since the last save
func (t *StateTracker) Save() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.dirty || isDryRun() {
		return nil
	}
	if err := WriteStateFile(t.stateFile, t.state); err != nil {
		return err
	}
	t.dirty = false
	return nil
}

// saveAllStates writes all state files that have changed
func saveAllStates() {
	trackersMutex.Lock()
	defer trackersMutex.Unlock()
	for _, t := range trackers {
		if err := t.Save(); err != nil {
			log.Printf("Writing state file failed: %v", err)
		}
	}
}

// saveStatesRegularly writes the state files in a fixed interval
func saveStatesRegularly() {
	ticker := time.NewTicker(stateSaveInterval)
	go func() {
		for range ticker.C {
			saveAllStates()
		}
	}()
}
