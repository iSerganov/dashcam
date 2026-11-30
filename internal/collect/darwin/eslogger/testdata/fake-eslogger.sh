#!/bin/sh
# Stands in for /usr/bin/eslogger in tests, without root. A test's wrapper script sets:
#   FAKE_LIST    the file printed for --list-events
#   FAKE_LINES   the files printed as eslogger's output
#   FAKE_STDERR  a line printed to stderr first
#   FAKE_PGID    a file the fake writes its process group ID to
#   FAKE_EXIT    exit with this status after the lines, instead of running until stopped
if [ "$1" = --list-events ]; then exec cat "$FAKE_LIST"; fi
if [ -n "$FAKE_PGID" ]; then ps -o pgid= -p $$ | tr -d ' ' > "$FAKE_PGID"; fi
if [ -n "$FAKE_STDERR" ]; then echo "$FAKE_STDERR" >&2; fi
if [ -n "$FAKE_LINES" ]; then cat $FAKE_LINES; fi
if [ -n "$FAKE_EXIT" ]; then exit "$FAKE_EXIT"; fi
exec sleep 600
