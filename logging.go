package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

func setupLogging(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	previous := log.Writer()
	// Persist first, even if the launching terminal has already been closed.
	log.SetOutput(io.MultiWriter(file, os.Stdout))
	return func() { log.SetOutput(previous); file.Close() }, nil
}
