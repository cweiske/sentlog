# sentlog <!-- omit in toc -->

## This is a Sentry Hackweek project! Development may stop anytime. You've been warned.<!-- omit in toc -->

`sentlog` is a command-line tool that can read arbitrary text files (e.g., webserver or database logs), search for specific user-defined patterns, and report the findings to Sentry.

## Table of Contents <!-- omit in toc -->
- [Introduction](#Introduction)
- [Downloads](#Downloads)
- [Building](#Building)
- [Command Line Arguments](#Command-Line-Arguments)
- [Example](#Example)
- [Configuration File](#Configuration-File)
- [State Files](#State-Files)
- [Log Level](#Log-Level)
- [About Patterns](#About-Patterns)

## Introduction

Sentry provides SDKs for a lot of different [platforms and frameworks](https://docs.sentry.io/). However, you might also want to use Sentry for parts of your infrastructure that were not developed by you, or don't have an integration with Sentry (yet): databases, web servers, and even operating system kernels. What do these tools have in common? They normally have some sort of output (i.e. logs), where both regular events and errors are usually logged. So why not parsing those logs and look for entries that look like errors? We can do that. And what platform do we usually use for error management? Sentry, of course!

And this is when `sentlog` steps in.

## Downloads

`sentlog` binaries can be downloaded from [GitHub releases](https://github.com/getsentry/sentlog/releases).

## Building

Building from source requires [Go](https://go.dev/dl/) 1.20 or later:

```sh
go build
```

This creates the `sentlog` binary in the current directory.
Static binaries for Linux and macOS are built into `out/` with:

```sh
make build-static-all
```

Run the tests with:

```sh
go test ./...
```

## Command Line Arguments

```sh
usage: sentlog [<flags>] [<file>]

Flags:
      --help             Show context-sensitive help (also try --help-long and --help-man).
  -p, --pattern=PATTERN  Pattern to look for
      --dry-run          Dry-run mode
      --no-follow        Do not wait for the new data (overrides the configuration file)
      --from-line=-1     Start reading from this line number (overrides the configuration file)
  -c, --config=CONFIG    Path to the configuration
  -v, --verbose          Print every match

Args:
  [<file>]  File to parse
```

`sentlog` can operate in two modes:

1. Basic: filename and pattern are specified on the command line
2. Advanced: using the configuration file provided by `--config` argument

When `--no-follow` or `--from-line` is given together with `--config`, it overrides the `follow` and `from_line_number` settings of all inputs in the configuration file.

## Example

The following example shows how you can run `sentlog` in Basic mode.

```sh
export SENTLOG_SENTRY_DSN="https://XXX@sentry.io/YYY"   # Your Sentry DSN
sentlog /var/log/postgresql/postgresql-9.6.log \
        -p '^%{DATESTAMP:timestamp}.*FATAL:.*host "%{IP:host}", user "%{USERNAME:user}", database "%{WORD:database}"'
```

...will watch the PostgreSQL log (`/var/log/postgresql/postgresql-9.6.log`) for events that look like this:

```
2019-05-21 08:51:09 GMT [11212]: FATAL: no pg_hba.conf entry for host "123.123.123.123", user "postgres", database "testdb"
```

`sentlog` will extract the timestamp, IP address, username, and database from the entry, and will add them as tags to the Sentry event.

## Configuration File

```yaml
---
# Sentry DSN (also can be configured via environment)
sentry_dsn: https://XXX@sentry.io/YYY
# Additional Grok pattern files
pattern_files:
  - ./patterns1.txt
  - ../patterns2.txt
# Optional: directory for state files (see "State Files")
state_dir: /var/lib/sentlog
# Optional: log level (debug, info, warn, error), see "Log Level"
log_level: info

# List of files that we want to watch
inputs:
  - file: /var/log/nginx/error.log
    # Optional: Sentry DSN for this input only (overrides the global sentry_dsn)
    sentry_dsn: https://AAA@sentry.io/BBB
    # Patterns to find and report
    patterns:
      - "%{NGINX_ERROR_LOG}"
    # Additional tags that will be added to the Sentry event
    tags:
      pattern: nginx_error
      custom: tag
    # Optional: where to store the read position of this file
    # Default: /var/lib/sentlog/offset.var.log.nginx.error.log
    state_file: /var/lib/sentlog/nginx-error.state
```

When every input has its own `sentry_dsn`, the global `sentry_dsn` (or `SENTLOG_SENTRY_DSN`) is not required.

## State Files

`sentlog` remembers how far it has read each log file, so that after a restart it continues where it stopped.
For every input file a state file is written every few seconds and on shutdown (`SIGINT`/`SIGTERM`).

The state file is a plain text file with three lines: the full path of the log file, the byte offset and the inode of the log file:

```
/var/log/syslog
123456
789012
```

State files are named after the log file, with `/` replaced by `.`: `/var/log/syslog` becomes `offset.var.log.syslog`.
They are stored in `/var/lib/sentlog/` when it is writable (usually as root);
otherwise in `$XDG_STATE_HOME/sentlog/`, falling back to `~/.local/state/sentlog/`.
Set `state_dir` in the configuration file to use another directory; sentlog creates it if needed and aborts when it is not writable.
Use `state_file` in an input's configuration to choose the path of a single state file; it takes precedence over `state_dir`.

On startup, a state file is used when it belongs to the same log file:

- Same inode: reading continues at the stored offset.
  If the file is now smaller than the offset (it was truncated), reading starts at the beginning.
- Different inode (the log file was rotated): reading starts at the beginning of the new file.

Without a state file (first start), `sentlog` reads the file from the beginning.
Only when no state file can be written at all (no usable state directory and no `state_file`), it starts at the end of the file.
An explicit `from_line_number` (`--from-line`) takes precedence over the state file.
In dry-run mode state files are read, but not written.

## Log Level

The amount of log output is set with `log_level` in the configuration file
or with the `SENTLOG_LOG_LEVEL` environment variable, which takes precedence:

| Level   | Output                                                         |
|---------|----------------------------------------------------------------|
| `debug` | Everything, including debug messages                           |
| `info`  | Default: startup and progress messages, warnings and errors    |
| `warn`  | Only warnings (e.g. unusable state files) and errors           |
| `error` | Only errors (e.g. failed writing of state files)               |

`warning` is accepted as an alias for `warn`.
An unknown value in `log_level` or `SENTLOG_LOG_LEVEL` aborts `sentlog`.
Fatal errors that stop `sentlog` are always logged.

```yaml
log_level: warn
```

```sh
SENTLOG_LOG_LEVEL=warn sentlog -c /etc/sentlog.yml
```

With systemd, the environment variable can be set in the service unit:

```ini
[Service]
Environment=SENTLOG_LOG_LEVEL=warn
```

The `--verbose` flag is independent of the log level: it prints the extracted fields of every match.

## About Patterns

`sentlog` uses [Grok patterns](https://www.elastic.co/guide/en/logstash/current/plugins-filters-grok.html#_grok_basics) to match your data. A cool thing about Grok expressions is that they can be nested, which lets you to define complex matching expressions based on smaller building blocks ([example](https://github.com/vjeantet/grok/blob/5a86c829f3c347ec23dbd632af2db0d3508c11ce/patterns/grok-patterns)).

This Grok debugger can be quite helpful when preparing your Grok expressions: https://grokdebug.herokuapp.com/
