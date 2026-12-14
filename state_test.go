package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/nxadm/tail"
	"github.com/stretchr/testify/assert"
)

func TestStateFileName(t *testing.T) {
	assert.Equal(t, "offset.var.log.syslog", stateFileName("/var/log/syslog"))
}

func TestWriteReadStateFile(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "sub", "offset.var.log.syslog")
	state := FileState{Path: "/var/log/syslog", Offset: 1234, Inode: 5678}

	assert.NoError(t, WriteStateFile(stateFile, state))

	content, err := os.ReadFile(stateFile)
	assert.NoError(t, err)
	assert.Equal(t, "/var/log/syslog\n1234\n5678\n", string(content))

	read, err := ReadStateFile(stateFile)
	assert.NoError(t, err)
	assert.Equal(t, &state, read)
}

func TestReadStateFileInvalid(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state")
	assert.NoError(t, os.WriteFile(stateFile, []byte("/var/log/syslog\nabc\n1\n"), 0644))
	_, err := ReadStateFile(stateFile)
	assert.Error(t, err)

	assert.NoError(t, os.WriteFile(stateFile, []byte("/var/log/syslog\n12\n"), 0644))
	_, err = ReadStateFile(stateFile)
	assert.Error(t, err)
}

func TestResumeSeekInfo(t *testing.T) {
	state := &FileState{Path: "/var/log/syslog", Offset: 100, Inode: 42}
	beginning := tail.SeekInfo{Offset: 0, Whence: io.SeekStart}

	assert.Equal(t, beginning, resumeSeekInfo(nil, "/var/log/syslog", 42, 200), "no state")
	assert.Equal(t, beginning, resumeSeekInfo(state, "/var/log/other", 42, 200), "different path")
	assert.Equal(t, tail.SeekInfo{Offset: 100, Whence: io.SeekStart},
		resumeSeekInfo(state, "/var/log/syslog", 42, 200), "same file")
	assert.Equal(t, beginning, resumeSeekInfo(state, "/var/log/syslog", 43, 200), "rotated")
	assert.Equal(t, beginning, resumeSeekInfo(state, "/var/log/syslog", 42, 50), "truncated")
}

func TestProcessFileWritesAndUsesState(t *testing.T) {
	transportMock := &TransportMock{}
	assert.NoError(t, sentry.Init(sentry.ClientOptions{Transport: transportMock}))

	dir := t.TempDir()
	logFile := filepath.Join(dir, "test.log")
	stateFile := filepath.Join(dir, "state")
	assert.NoError(t, os.WriteFile(logFile, []byte("line one\nline two\n"), 0644))

	follow := false
	input := &FileInputConfig{
		File:      logFile,
		Follow:    &follow,
		Patterns:  []string{"^line %{WORD:n}$"},
		StateFile: stateFile,
	}
	g := initGrokProcessor()

	wg.Add(1)
	processFile(input, g)

	state, err := ReadStateFile(stateFile)
	assert.NoError(t, err)
	assert.Equal(t, logFile, state.Path)
	assert.Equal(t, int64(18), state.Offset)
	info, err := os.Stat(logFile)
	assert.NoError(t, err)
	assert.Equal(t, fileInode(info), state.Inode)
	assert.Len(t, transportMock.Events(), 2)

	// Append data and resume from the state file
	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0644)
	assert.NoError(t, err)
	_, err = f.WriteString("line three\n")
	assert.NoError(t, err)
	f.Close()

	wg.Add(1)
	processFile(input, g)

	state, err = ReadStateFile(stateFile)
	assert.NoError(t, err)
	assert.Equal(t, int64(29), state.Offset)
	// Only the new line has been read
	assert.Len(t, transportMock.Events(), 3)
	assert.Equal(t, "line three", transportMock.lastEvent.Message)
}

func TestResolveStateDirConfigured(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	resolved, err := resolveStateDir(dir)
	assert.NoError(t, err)
	assert.Equal(t, dir, resolved)
	assert.DirExists(t, dir, "directory is created")

	// A path below a regular file cannot be created
	file := filepath.Join(t.TempDir(), "file")
	assert.NoError(t, os.WriteFile(file, nil, 0644))
	_, err = resolveStateDir(filepath.Join(file, "state"))
	assert.Error(t, err)
}

func TestGetStateFilePath(t *testing.T) {
	stateDir, stateDirErr = "/srv/sentlog", nil
	t.Cleanup(func() { stateDir, stateDirErr = "", nil })

	path, err := getStateFilePath(&FileInputConfig{}, "/var/log/syslog")
	assert.NoError(t, err)
	assert.Equal(t, "/srv/sentlog/offset.var.log.syslog", path)

	path, err = getStateFilePath(&FileInputConfig{StateFile: "/tmp/my.state"}, "/var/log/syslog")
	assert.NoError(t, err)
	assert.Equal(t, "/tmp/my.state", path, "state_file wins over state_dir")
}
