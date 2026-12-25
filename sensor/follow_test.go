package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFollowReadsEveryLineAcrossRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tetragon.log")
	lines := make(chan []byte, 16)
	var status fileStatus
	go follow(t.Context(), path, lines, status.set)
	next := func() string {
		select {
		case line := <-lines:
			return string(line)
		case <-time.After(5 * time.Second):
			return "nothing"
		}
	}
	require.Eventually(t, func() bool { return status.get() != nil }, 5*time.Second, 5*time.Millisecond)

	file, err := os.Create(path)
	require.NoError(t, err)
	write := func(text string) {
		_, err := file.WriteString(text)
		require.NoError(t, err)
	}
	write("one\ntw")
	assert.Equal(t, "one\n", next())
	write("o\n")
	assert.Equal(t, "two\n", next())
	assert.NoError(t, status.get())

	require.NoError(t, os.Rename(path, path+".old"))
	write("last of the old file\n")
	require.NoError(t, os.WriteFile(path, []byte("first of the new file\n"), 0o600))
	assert.Equal(t, "last of the old file\n", next())
	assert.Equal(t, "first of the new file\n", next())

	require.NoError(t, os.Truncate(path, 0))
	time.Sleep(2 * pollEvery)
	require.NoError(t, os.WriteFile(path, []byte("after\n"), 0o600))
	assert.Equal(t, "after\n", next())
}
