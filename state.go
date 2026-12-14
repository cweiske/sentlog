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

	// Directory for state files, set by initStateDir
	stateDir    string
	stateDirErr = errors.New("state directory not initialized")
)

// stateFileName returns the name of the state file for the given absolute
// log file path: "offset" + path with all "/" replaced by "."
func stateFileName(absFilePath string) string {
	return "offset" + strings.ReplaceAll(filepath.ToSlash(absFilePath), "/", ".")
}

// checkWritableDir creates the directory if needed and checks that
// we are able to create files in it.
func checkWritableDir(dir string, perm os.FileMode) error {
	if err := os.MkdirAll(dir, perm); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return err
	}
	f.Close()
	os.Remove(f.Name())
	return nil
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

// resolveStateDir determines the directory for state files:
// the configured directory if given, otherwise /var/lib/sentlog if writable,
// and the user's state directory as last resort.
func resolveStateDir(configured string) (string, error) {
	if configured != "" {
		if err := checkWritableDir(configured, 0755); err != nil {
			return "", fmt.Errorf("configured state directory \"%s\" is not writable: %w", configured, err)
		}
		return configured, nil
	}

	if err := checkWritableDir(systemStateDir, 0755); err == nil {
		return systemStateDir, nil
	}

	dir, err := userStateDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine state directory: %w", err)
	}
	if err := checkWritableDir(dir, 0700); err != nil {
		return "", fmt.Errorf("state directory \"%s\" is not writable: %w", dir, err)
	}
	return dir, nil
}

// initStateDir sets the directory for state files.
// A configured directory that cannot be used is a fatal error;
// without a usable default directory only inputs with state_file get state.
func initStateDir(configured string) {
	stateDir, stateDirErr = resolveStateDir(configured)
	if stateDirErr != nil {
		if configured != "" {
			log.Fatal(stateDirErr)
		}
		log.Printf("No default state directory: %v", stateDirErr)
		return
	}
	log.Printf("Using state directory \"%s\"", stateDir)
}

// getStateFilePath returns the configured state file path,
// or the default one in the state directory.
func getStateFilePath(fileInput *FileInputConfig, absFilePath string) (string, error) {
	if fileInput.StateFile != "" {
		return fileInput.StateFile, nil
	}
	if stateDirErr != nil {
		return "", stateDirErr
	}
	return filepath.Join(stateDir, stateFileName(absFilePath)), nil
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
// Without a (matching) state the file is read from the beginning.
func resumeSeekInfo(state *FileState, absFilePath string, inode uint64, size int64) tail.SeekInfo {
	if state == nil || state.Path != absFilePath {
		log.Printf("No state for \"%s\", reading from the beginning", absFilePath)
		return tail.SeekInfo{Offset: 0, Whence: io.SeekStart}
	}
	if state.Inode != inode {
		// File has been rotated: read the new file from the start
		log.Printf("Inode of \"%s\" changed, reading from the beginning", absFilePath)
		return tail.SeekInfo{Offset: 0, Whence: io.SeekStart}
	}
	if state.Offset > size {
		// File has been truncated
		log.Printf("\"%s\" is smaller than the stored offset, reading from the beginning", absFilePath)
		return tail.SeekInfo{Offset: 0, Whence: io.SeekStart}
	}
	log.Printf("Resuming \"%s\" at offset %d", absFilePath, state.Offset)
	return tail.SeekInfo{Offset: state.Offset, Whence: io.SeekStart}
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
