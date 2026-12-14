package main

import (
	"os"

	"github.com/getsentry/sentry-go"
	"gopkg.in/yaml.v3"
)

type FileInputConfig struct {
	File           string
	SentryDsn      string `yaml:"sentry_dsn"`
	Follow         *bool
	FromLineNumber *int   `yaml:"from_line_number"`
	StateFile      string `yaml:"state_file"`
	Patterns       []string
	Tags           map[string]string

	// Sentry client for SentryDsn, created by initSentry
	client *sentry.Client
}

type Config struct {
	SentryDsn    string   `yaml:"sentry_dsn"`
	PatternFiles []string `yaml:"pattern_files"`
	StateDir     string   `yaml:"state_dir"`
	LogLevel     string   `yaml:"log_level"`
	Inputs       []FileInputConfig
}

func ReadConfigFromFile(filename string) (*Config, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	config := Config{}
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	err = decoder.Decode(&config)
	if err != nil {
		return &config, err
	}

	return &config, nil
}
