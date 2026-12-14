package main

import (
	"os"
	"path"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReadConfigFromFile(t *testing.T) {
	temporaryDirectory, err := os.MkdirTemp(os.TempDir(), "sentlog-*")
	if err != nil {
		t.Fatalf("creating temporary directory: %v", err)
	}

	t.Cleanup(func() {
		err := os.RemoveAll(temporaryDirectory)
		if err != nil {
			t.Log(err)
		}
	})

	// Write temporary file
	payload := []byte(`---
# Sentry DSN (also can be configured via environment)
sentry_dsn: https://XXX@sentry.io/YYY
# Additional Grok pattern files
pattern_files:
  - ./patterns1.txt
  - ../patterns2.txt
# Directory for state files
state_dir: /srv/sentlog

# List of files that we want to watch
inputs:
  - file: /var/log/nginx/error.log
    # Patterns to find and report
    patterns:
      - "%{NGINX_ERROR_LOG}"
    # Additional tags that will be added to the Sentry event
    tags:
      pattern: nginx_error
      custom: tag
    state_file: /tmp/nginx.state
    sentry_dsn: https://AAA@sentry.io/BBB`)
	fileName := path.Join(temporaryDirectory, "config.yml")
	err = os.WriteFile(fileName, payload, 0644)
	if err != nil {
		t.Fatalf("writing temporary file: %v", err)
	}

	config, err := ReadConfigFromFile(fileName)
	if err != nil {
		t.Error(err)
	}

	assert.Equal(t, &Config{
		SentryDsn:    "https://XXX@sentry.io/YYY",
		PatternFiles: []string{"./patterns1.txt", "../patterns2.txt"},
		StateDir:     "/srv/sentlog",
		Inputs: []FileInputConfig{
			{
				File:           "/var/log/nginx/error.log",
				SentryDsn:      "https://AAA@sentry.io/BBB",
				Follow:         nil,
				FromLineNumber: nil,
				Patterns:       []string{"%{NGINX_ERROR_LOG}"},
				Tags: map[string]string{
					"pattern": "nginx_error",
					"custom":  "tag",
				},
				StateFile: "/tmp/nginx.state",
			},
		},
	}, config)
}

func TestApplyCmdArgOverrides(t *testing.T) {
	follow := true
	fromLine := 5
	newConfig := func() *Config {
		return &Config{Inputs: []FileInputConfig{
			{File: "/a.log", Follow: &follow, FromLineNumber: &fromLine},
			{File: "/b.log"},
		}}
	}

	// Flags not given: config stays untouched
	noFollow := true
	cmdFromLine := 10
	config := newConfig()
	applyCmdArgOverrides(config, &CmdArgs{noFollow: &noFollow, fromLineNumber: &cmdFromLine})
	assert.True(t, *config.Inputs[0].Follow)
	assert.Equal(t, 5, *config.Inputs[0].FromLineNumber)
	assert.Nil(t, config.Inputs[1].Follow)
	assert.Nil(t, config.Inputs[1].FromLineNumber)

	// Flags given: all inputs are overridden
	config = newConfig()
	applyCmdArgOverrides(config, &CmdArgs{
		noFollow: &noFollow, noFollowSet: true,
		fromLineNumber: &cmdFromLine, fromLineNumberSet: true,
	})
	for _, input := range config.Inputs {
		assert.False(t, *input.Follow)
		assert.Equal(t, 10, *input.FromLineNumber)
	}
	assert.True(t, follow, "original value must not be modified")
}
