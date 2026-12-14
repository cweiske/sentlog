package main

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"github.com/getsentry/sentry-go"
	"github.com/sirupsen/logrus"
)

type CmdArgs struct {
	file           *string
	pattern        *string
	dryRun         *bool
	noFollow       *bool
	verbose        *bool
	fromLineNumber *int
	config         *string

	noFollowSet       bool
	fromLineNumberSet bool
}

var (
	_isDryRun bool
	_verbose  bool
)

var log = logrus.New()

func isDryRun() bool {
	return _isDryRun
}

func isVerbose() bool {
	return _verbose
}

func initSentry(config *Config) {
	if isDryRun() {
		log.Println("Dry-run mode enabled, not initializing Sentry client")
		return
	}

	// Inputs with their own DSN get their own client
	var inputsWithoutDsn []string
	for i := range config.Inputs {
		input := &config.Inputs[i]
		if input.SentryDsn == "" {
			inputsWithoutDsn = append(inputsWithoutDsn, input.File)
			continue
		}
		client, err := sentry.NewClient(sentry.ClientOptions{Dsn: input.SentryDsn})
		if err != nil {
			log.Fatalf("Sentry initialization for \"%s\" failed: %v\n", input.File, err)
		}
		input.client = client
	}

	dsn := ""

	if config.SentryDsn != "" {
		dsn = config.SentryDsn
	} else {
		dsn = os.Getenv("SENTLOG_SENTRY_DSN")
	}

	if dsn == "" {
		if len(inputsWithoutDsn) > 0 {
			log.Fatalf(
				"No DSN found for \"%s\":",
				strings.Join(inputsWithoutDsn, "\", \""),
			)
		}
		return
	}

	err := sentry.Init(sentry.ClientOptions{Dsn: dsn})
	if err != nil {
		log.Fatalf("Sentry initialization failed: %v\n", err)
	}
}

// Flushes the global and all per-input Sentry clients
func flushSentry(config *Config, timeout time.Duration) {
	sentry.Flush(timeout)
	for i := range config.Inputs {
		if client := config.Inputs[i].client; client != nil {
			client.Flush(timeout)
		}
	}
}

// Catches Ctrl-C
func catchInterrupt(config *Config) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-c
		log.Println("Cleaning up...")
		saveAllStates()
		flushSentry(config, 5*time.Second)
		os.Exit(1)
	}()
}

// parseLogLevel converts a log level name into a logrus level
func parseLogLevel(level string) (logrus.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return logrus.DebugLevel, nil
	case "info":
		return logrus.InfoLevel, nil
	case "warn", "warning":
		return logrus.WarnLevel, nil
	case "error":
		return logrus.ErrorLevel, nil
	}
	return logrus.InfoLevel, fmt.Errorf("unknown log level \"%s\"", level)
}

func initLogging() {
	log.SetFormatter(&logrus.TextFormatter{
		FullTimestamp: true,
	})
	log.SetLevel(logrus.InfoLevel)

	if env := os.Getenv("SENTLOG_LOG_LEVEL"); env != "" {
		level, err := parseLogLevel(env)
		if err != nil {
			log.Fatalf("SENTLOG_LOG_LEVEL: %v", err)
		}
		log.SetLevel(level)
	}
}

// applyConfigLogLevel sets the log level from the configuration file,
// unless the SENTLOG_LOG_LEVEL environment variable is set.
func applyConfigLogLevel(config *Config) {
	if config.LogLevel == "" || os.Getenv("SENTLOG_LOG_LEVEL") != "" {
		return
	}
	level, err := parseLogLevel(config.LogLevel)
	if err != nil {
		log.Fatalf("log_level in configuration file: %v", err)
	}
	log.SetLevel(level)
}

func showGreeting() {

}

// applyCmdArgOverrides lets command line flags given by the user
// override the settings of all inputs in the configuration file
func applyCmdArgOverrides(config *Config, args *CmdArgs) {
	for i := range config.Inputs {
		if args.noFollowSet {
			follow := !*args.noFollow
			config.Inputs[i].Follow = &follow
		}
		if args.fromLineNumberSet {
			fromLineNumber := *args.fromLineNumber
			config.Inputs[i].FromLineNumber = &fromLineNumber
		}
	}
}

func main() {
	initLogging()

	args := CmdArgs{}
	args.file = kingpin.Arg("file", "File to parse").String()
	args.pattern = kingpin.Flag("pattern", "Pattern to look for").Short('p').String()
	args.dryRun = kingpin.Flag("dry-run", "Dry-run mode").Default("false").Bool()
	args.noFollow = kingpin.Flag("no-follow", "Do not wait for the new data (overrides the configuration file)").
		IsSetByUser(&args.noFollowSet).Bool()
	args.fromLineNumber = kingpin.Flag("from-line", "Start reading from this line number (overrides the configuration file)").
		IsSetByUser(&args.fromLineNumberSet).Default("-1").Int()
	args.config = kingpin.Flag("config", "Path to the configuration").Short('c').String()
	args.verbose = kingpin.Flag("verbose", "Print every match").Short('v').Default("false").Bool()
	kingpin.Parse()

	showGreeting()

	_isDryRun = *args.dryRun
	_verbose = *args.verbose

	var config *Config

	if *args.config == "" {
		if *args.pattern == "" || *args.file == "" {
			log.Fatalln("Both file and pattern have to be specified, aborting")
		}

		log.Println("Using parameters from the command line")
		follow := !*args.noFollow
		config = &Config{
			SentryDsn: "",
			Inputs: []FileInputConfig{
				FileInputConfig{
					File:           *args.file,
					Follow:         &follow,
					FromLineNumber: args.fromLineNumber,
					Patterns:       []string{*args.pattern},
				},
			},
		}
	} else {
		if *args.pattern != "" || *args.file != "" {
			log.Fatalln("No pattern/file allowed when configuration file is provided, aborting")
		}

		configPath := *args.config
		parsedConfig, err := ReadConfigFromFile(configPath)
		if err != nil {
			log.Fatal(err)
		}
		config = parsedConfig
		applyConfigLogLevel(config)
		log.Println("Using parameters from the configuration file")
		log.Printf("Configuration file loaded: \"%s\"\n", configPath)
		applyCmdArgOverrides(config, &args)
	}

	initSentry(config)
	catchInterrupt(config)
	runWithConfig(config)
}
