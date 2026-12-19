package datamanagement

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestPasswordCipherRejectsExcessiveThreads(t *testing.T) {
	derivation := KeyDerivation{
		Algorithm: keyDerivationAlgorithm,
		Salt:      []byte("0123456789abcdef"),
		Time:      1,
		MemoryKiB: 8,
		Threads:   maxKeyDerivationThreads + 1,
	}
	if _, err := passwordCipher("pw", &derivation); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("threads over cap: want ErrBackupInvalid, got %v", err)
	}
}

func TestReadBackupArchiveRefusesTotalOversizedArchive(t *testing.T) {
	// Three plugin files of 50 MiB each: every entry fits under
	// maxArchiveEntryBytes (64 MiB), yet their sum (150 MiB) exceeds
	// maxArchiveTotalBytes (128 MiB).
	const entrySize = 50 << 20
	payload := bytes.Repeat([]byte(" "), entrySize)
	plugins := []pluginEntry{
		{ID: "author/one"},
		{ID: "author/two"},
		{ID: "author/three"},
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	manifest := Manifest{
		Format:   backupFormat,
		Version:  backupFormatVersion,
		Sections: []Section{SectionPlugins},
		Secrets:  SecretsManifest{Mode: SecretsNone},
	}
	if err := writeJSONEntry(writer, manifestFileName, manifest); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := writeJSONEntry(writer, dataFileName, archiveData{Plugins: plugins}); err != nil {
		t.Fatalf("write data: %v", err)
	}
	for _, plugin := range plugins {
		entry, err := writer.Create(pluginSourcePrefix + PluginSourceFileName(plugin.ID))
		if err != nil {
			t.Fatalf("create plugin entry: %v", err)
		}
		if _, err := entry.Write(payload); err != nil {
			t.Fatalf("write plugin entry: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	if _, err := readBackupArchive(buffer.Bytes(), ""); !errors.Is(err, ErrBackupInvalid) || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("want total archive limit error, got %v", err)
	}
}
