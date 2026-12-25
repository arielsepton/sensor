package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"time"
)

const pollEvery = 200 * time.Millisecond

// follow sends each line of a file that another process appends to, and moves to the new file when
// that process rotates it. It reports nil when the file is readable, and the error when it is not.
func follow(ctx context.Context, path string, lines chan<- []byte, report func(error)) {
	for ctx.Err() == nil {
		file, err := os.Open(path)
		report(err)
		if err != nil {
			pause(ctx, pollEvery)
			continue
		}
		followFile(ctx, file, path, lines)
		file.Close()
	}
}

func followFile(ctx context.Context, file *os.File, path string, lines chan<- []byte) {
	reader := bufio.NewReader(file)
	var partial []byte
	rotated := false
	for {
		chunk, err := reader.ReadBytes('\n')
		partial = append(partial, chunk...)
		if err == nil {
			select {
			case lines <- partial:
			case <-ctx.Done():
				return
			}
			partial = nil
			continue
		}
		// The writer can append between the last read and the rotation, so read once more after it.
		if !errors.Is(err, io.EOF) || rotated {
			return
		}
		if rotated = replaced(file, path); !rotated && !pause(ctx, pollEvery) {
			return
		}
	}
}

func replaced(file *os.File, path string) bool {
	opened, err := file.Stat()
	if err != nil {
		return true
	}
	current, err := os.Stat(path)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	position, err := file.Seek(0, io.SeekCurrent)
	return !os.SameFile(opened, current) || err == nil && current.Size() < position
}

func pause(ctx context.Context, duration time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(duration):
		return true
	}
}
