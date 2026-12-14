package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/araddon/dateparse"
	"github.com/getsentry/sentry-go"
	"github.com/nxadm/tail"
	"github.com/vjeantet/grok"
)

const MessageField = "message"
const TimeStampField = "timestamp"

// Used to coordinate per-file goroutines we spawn
var wg sync.WaitGroup

// Mutex for logging
var printMutex sync.Mutex

func printMap(m map[string]string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		fmt.Printf("%+15s: %s\n", k, m[k])
	}
	fmt.Println()
}

func captureEvent(line string, values map[string]string, hub *sentry.Hub) {
	if isDryRun() {
		return
	}

	message := values[MessageField]
	if message == "" {
		message = line
	}

	// Attempt to parse the timestamp
	timestamp := parseTimestamp(values[TimeStampField])

	scope := hub.Scope()

	for key, value := range values {
		if value == "" {
			continue
		}
		scope.SetTag(key, value)
	}

	if timestamp != 0 {
		scope.SetTag("parsed_timestamp", strconv.FormatInt(timestamp, 10))
	}

	scope.SetLevel(sentry.LevelError)

	scope.SetExtra("log_entry", line)

	hub.CaptureMessage(message)
}

func parseTimestamp(str string) int64 {
	fallback := int64(0)
	if str == "" {
		return fallback
	}

	time, err := dateparse.ParseLocal(str)
	if err != nil {
		return fallback
	}

	return time.Unix()
}

func processLine(line string, patterns []string, g *grok.Grok, hub *sentry.Hub) {
	var parsedValues map[string]string

	// Try all patterns
	for _, pattern := range patterns {
		values, err := g.Parse(pattern, line)
		if err != nil {
			log.Fatalf("grok parsing failed: %v\n", err)
		}

		if len(values) != 0 {
			parsedValues = values
			hub.Scope().SetExtra("pattern", pattern)
			break
		}
	}

	if len(parsedValues) == 0 {
		return
	}

	captureEvent(line, parsedValues, hub)

	if isVerbose() {
		printMutex.Lock()
		log.Println("Entry found:")
		printMap(parsedValues)
		printMutex.Unlock()
	}
}

func initGrokProcessor() *grok.Grok {
	g, err := grok.NewWithConfig(&grok.Config{NamedCapturesOnly: true})
	if err != nil {
		log.Fatalf("Grok engine initialization failed: %v\n", err)
	}

	if err := AddDefaultPatterns(g); err != nil {
		log.Fatalf("Processing default patterns: %v\n", err)
	}
	return g
}

func getSeekInfo(file *os.File, fromLineNumber int) tail.SeekInfo {
	if fromLineNumber < 0 {
		// By default: from the end
		return tail.SeekInfo{
			Offset: 0,
			Whence: io.SeekEnd,
		}
	} else {
		// Seek to the line number
		scanner := bufio.NewScanner(file)
		pos := int64(0)
		scanLines := func(data []byte, atEOF bool) (advance int, token []byte, err error) {
			advance, token, err = bufio.ScanLines(data, atEOF)
			pos += int64(advance)
			return
		}
		scanner.Split(scanLines)
		for i := 0; i < fromLineNumber; i++ {
			dataAvailable := scanner.Scan()
			if !dataAvailable {
				break
			}
		}
		return tail.SeekInfo{
			Offset: pos,
			Whence: io.SeekStart,
		}
	}
}

// newHubForInput returns a hub using the input's own Sentry client,
// or a clone of the global hub when the input has no DSN of its own.
func newHubForInput(fileInput *FileInputConfig) *sentry.Hub {
	if fileInput.client != nil {
		return sentry.NewHub(fileInput.client, sentry.NewScope())
	}
	return sentry.CurrentHub().Clone()
}

func processFile(fileInput *FileInputConfig, g *grok.Grok) {
	defer wg.Done()

	absFilePath, err := filepath.Abs(fileInput.File)
	if err != nil {
		log.Fatal(err)
	}
	file, err := os.Open(absFilePath)
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		log.Fatal(err)
	}
	if info.IsDir() {
		log.Fatal("Directory paths are not allowed, exiting")
	}

	log.Printf("Reading input from file \"%s\"", absFilePath)

	// One hub per file/goroutine
	hub := newHubForInput(fileInput)
	scope := hub.PushScope()
	scope.SetTag("file_input_path", absFilePath)
	scope.SetTags(fileInput.Tags)

	fromLineNumber := -1
	if fileInput.FromLineNumber != nil {
		fromLineNumber = *fileInput.FromLineNumber
	}

	inode := fileInode(info)

	// Determine the start position: an explicit line number wins,
	// then the state file (beginning of the file when there is none yet).
	// Without any usable state file location: the end of the file.
	var stateTracker *StateTracker
	stateFile, err := getStateFilePath(fileInput, absFilePath)
	if err != nil {
		log.Printf("Not using a state file for \"%s\": %v", absFilePath, err)
	}

	var seekInfo tail.SeekInfo
	if fromLineNumber < 0 && stateFile != "" {
		seekInfo = resumeSeekInfo(loadState(stateFile, absFilePath), absFilePath, inode, info.Size())
	} else {
		seekInfo = getSeekInfo(file, fromLineNumber)
	}

	if stateFile != "" {
		startOffset := seekInfo.Offset
		if seekInfo.Whence == io.SeekEnd {
			startOffset = info.Size()
		}
		stateTracker = NewStateTracker(stateFile, FileState{Path: absFilePath, Offset: startOffset, Inode: inode})
		log.Printf("Using state file \"%s\"", stateFile)
	}

	follow := true
	if fileInput.Follow != nil {
		follow = *fileInput.Follow
	}

	tailFile, err := tail.TailFile(
		absFilePath,
		tail.Config{
			Follow:   follow,
			Location: &seekInfo,
			ReOpen:   follow,
			Logger:   log,
		})
	if err != nil {
		log.Fatal(err)
	}

	prevLineNum := 0
	for line := range tailFile.Lines {
		hub.WithScope(func(_ *sentry.Scope) {
			processLine(line.Text, fileInput.Patterns, g, hub)
		})

		if !isDryRun() {
			hub.AddBreadcrumb(&sentry.Breadcrumb{
				Message: line.Text,
				Level:   sentry.LevelInfo,
			}, nil)
		}

		if stateTracker != nil {
			// tail resets the line number when it re-opens a rotated
			// or truncated file; the inode may have changed then.
			if line.Num <= prevLineNum {
				if newInfo, err := os.Stat(absFilePath); err == nil {
					inode = fileInode(newInfo)
				}
			}
			stateTracker.Update(line.SeekInfo.Offset, inode)
		}
		prevLineNum = line.Num
	}

	if stateTracker != nil {
		if err := stateTracker.Save(); err != nil {
			log.Printf("Writing state file failed: %v", err)
		}
	}

	log.Printf("Finished reading from \"%s\", flushing events...\n", absFilePath)
	hub.Flush(10 * time.Second)
}

func runWithConfig(config *Config) {
	if isVerbose() {
		log.Println("Verbose mode enabled, printing every match")
	}

	g := initGrokProcessor()

	// Load patterns
	for _, filename := range config.PatternFiles {
		err := ReadPatternsFromFile(g, filename)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("Loaded additional patterns from \"%s\"\n", filename)
	}

	if len(config.Inputs) == 0 {
		log.Fatalln("No file inputs specified, aborting")
	}

	initStateDir(config.StateDir)
	saveStatesRegularly()

	// Process file inputs
	for i := range config.Inputs {
		wg.Add(1)
		go processFile(&config.Inputs[i], g)
	}

	wg.Wait()
}
