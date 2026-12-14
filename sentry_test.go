package main

import (
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
)

func TestInitSentryPerInputDsn(t *testing.T) {
	t.Setenv("SENTLOG_SENTRY_DSN", "")
	_isDryRun = false

	dsn := "https://public@example.com/42"
	config := &Config{
		Inputs: []FileInputConfig{
			{File: "/var/log/a.log", SentryDsn: dsn},
		},
	}

	initSentry(config)

	input := &config.Inputs[0]
	if assert.NotNil(t, input.client) {
		assert.Equal(t, dsn, input.client.Options().Dsn)
	}

	hub := newHubForInput(input)
	assert.Same(t, input.client, hub.Client())
	assert.NotSame(t, sentry.CurrentHub(), hub)
}

func TestNewHubForInputWithoutDsn(t *testing.T) {
	transportMock := &TransportMock{}
	assert.NoError(t, sentry.Init(sentry.ClientOptions{Transport: transportMock}))

	hub := newHubForInput(&FileInputConfig{File: "/var/log/b.log"})
	assert.Same(t, sentry.CurrentHub().Client(), hub.Client())
}
