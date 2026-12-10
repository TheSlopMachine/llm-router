package datamanagement

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func installBackupKey(t *testing.T) {
	t.Helper()
	testutil.InstallTestCredentialKey(t)
}

func sampleBackupContent(mode SecretsMode) *backupContent {
	content := &backupContent{
		createdAt:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		routerVersion: "9.9.9",
		sections:      []Section{SectionProviders, SectionTokens},
		secrets:       mode,
	}
	content.providers = []backupProvider{{
		instance: &models.ProviderInstance{ID: "p1", Name: "Provider One", TypeKey: "custom"},
		credentials: []*models.Credential{{
			ID:         "c1",
			ProviderID: "p1",
			Label:      "primary",
			Data:       map[string]any{"api_key": "sk-very-secret"},
			Order:      3,
		}},
	}}
	if mode == SecretsNone {
		content.providers[0].credentials = nil
	}
	if mode != SecretsNone {
		content.tokens = []*models.RouterToken{{ID: "t1", Name: "ci", TokenHash: "hash-of-token", CreatedAt: content.createdAt}}
	}
	return content
}

func roundTrip(t *testing.T, mode SecretsMode, exportPassword, importPassword string) (*backupContent, []byte, error) {
	t.Helper()
	codec, manifest, err := newExportSecrets(mode, exportPassword)
	if err != nil {
		t.Fatalf("export secrets (%s): %v", mode, err)
	}
	archive, err := writeBackupArchive(sampleBackupContent(mode), codec, manifest)
	if err != nil {
		t.Fatalf("write archive (%s): %v", mode, err)
	}
	content, err := readBackupArchive(archive, importPassword)
	return content, archive, err
}

func TestArchiveRoundTripPerSecretsMode(t *testing.T) {
	installBackupKey(t)
	for _, mode := range []SecretsMode{SecretsRouterKey, SecretsPassword, SecretsPlain} {
		t.Run(string(mode), func(t *testing.T) {
			content, archive, err := roundTrip(t, mode, "correct horse", "correct horse")
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if content.secrets != mode || content.routerVersion != "9.9.9" || !content.has(SectionTokens) {
				t.Fatalf("manifest fields lost: %+v", content.info())
			}
			if len(content.providers) != 1 || len(content.providers[0].credentials) != 1 {
				t.Fatalf("providers: %+v", content.providers)
			}
			credential := content.providers[0].credentials[0]
			if credential.Data["api_key"] != "sk-very-secret" || credential.ProviderID != "p1" || credential.Order != 3 || credential.Label != "primary" {
				t.Fatalf("credential: %+v", credential)
			}
			if len(content.tokens) != 1 || content.tokens[0].TokenHash != "hash-of-token" {
				t.Fatalf("tokens: %+v", content.tokens)
			}
			leaks := bytes.Contains(readEntry(t, archive, dataFileName), []byte("sk-very-secret"))
			if leaks != (mode == SecretsPlain) {
				t.Fatalf("secret visible in data.json = %v for mode %s", leaks, mode)
			}
		})
	}
}

func TestSecretsNoneCarriesNoSecrets(t *testing.T) {
	installBackupKey(t)
	content, archive, err := roundTrip(t, SecretsNone, "", "")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if content.hasSecrets() {
		t.Fatal("a none backup must report no secrets")
	}
	data := readEntry(t, archive, dataFileName)
	if bytes.Contains(data, []byte("sk-very-secret")) {
		t.Fatal("a none backup must not hold the credential value")
	}
}

func TestImportRejectsWrongOrMissingPassword(t *testing.T) {
	installBackupKey(t)
	_, archive, _ := roundTrip(t, SecretsPassword, "right password", "right password")
	if _, err := readBackupArchive(archive, ""); !errors.Is(err, ErrBackupPasswordRequired) {
		t.Errorf("missing password: want ErrBackupPasswordRequired, got %v", err)
	}
	if _, err := readBackupArchive(archive, "wrong password"); !errors.Is(err, ErrBackupPasswordWrong) {
		t.Errorf("wrong password: want ErrBackupPasswordWrong, got %v", err)
	}
}

func TestImportRejectsAnotherRoutersKey(t *testing.T) {
	installBackupKey(t)
	_, archive, _ := roundTrip(t, SecretsRouterKey, "", "")
	otherKey := bytes.Repeat([]byte{0x11}, credentialcipher.KeySize)
	if err := credentialcipher.Install(otherKey); err != nil {
		t.Fatalf("install other key: %v", err)
	}
	t.Cleanup(func() { testutil.InstallTestCredentialKey(t) })
	if _, err := readBackupArchive(archive, ""); !errors.Is(err, ErrBackupKeyMismatch) {
		t.Fatalf("want ErrBackupKeyMismatch, got %v", err)
	}
}

func TestExportSecretsValidation(t *testing.T) {
	installBackupKey(t)
	if _, _, err := newExportSecrets(SecretsPassword, ""); err == nil {
		t.Error("a password backup without a password must fail")
	}
	if _, _, err := newExportSecrets(SecretsMode("rot13"), ""); err == nil {
		t.Error("an unknown mode must fail")
	}
	_, manifest, err := newExportSecrets(SecretsPassword, "pw")
	if err != nil {
		t.Fatalf("password export: %v", err)
	}
	derivation := manifest.KeyDerivation
	if derivation == nil || derivation.Algorithm != "argon2id" || len(derivation.Salt) != keyDerivationSaltBytes || len(manifest.Check) == 0 {
		t.Fatalf("manifest: %+v", manifest)
	}
	_, second, _ := newExportSecrets(SecretsPassword, "pw")
	if bytes.Equal(derivation.Salt, second.KeyDerivation.Salt) {
		t.Error("each password backup needs a fresh salt")
	}
	for _, mode := range []SecretsMode{SecretsNone, SecretsPlain} {
		_, manifest, err := newExportSecrets(mode, "")
		if err != nil || len(manifest.Check) != 0 || manifest.KeyDerivation != nil {
			t.Errorf("%s manifest: %+v %v", mode, manifest, err)
		}
	}
}

func TestPasswordCipherRejectsUnsafeDerivations(t *testing.T) {
	good := KeyDerivation{Algorithm: keyDerivationAlgorithm, Salt: []byte("0123456789abcdef"), Time: 1, MemoryKiB: 8, Threads: 1}
	if _, err := passwordCipher("pw", &good); err != nil {
		t.Fatalf("minimal derivation: %v", err)
	}
	mutate := map[string]func(*KeyDerivation){
		"other algorithm": func(d *KeyDerivation) { d.Algorithm = "scrypt" },
		"empty salt":      func(d *KeyDerivation) { d.Salt = nil },
		"zero time":       func(d *KeyDerivation) { d.Time = 0 },
		"time over cap":   func(d *KeyDerivation) { d.Time = maxKeyDerivationTime + 1 },
		"zero memory":     func(d *KeyDerivation) { d.MemoryKiB = 0 },
		"memory over cap": func(d *KeyDerivation) { d.MemoryKiB = maxKeyDerivationMemoryKiB + 1 },
		"zero threads":    func(d *KeyDerivation) { d.Threads = 0 },
	}
	for name, change := range mutate {
		bad := good
		change(&bad)
		if _, err := passwordCipher("pw", &bad); !errors.Is(err, ErrBackupInvalid) {
			t.Errorf("%s: want ErrBackupInvalid, got %v", name, err)
		}
	}
	if _, err := passwordCipher("pw", nil); !errors.Is(err, ErrBackupInvalid) {
		t.Errorf("nil derivation: want ErrBackupInvalid, got %v", err)
	}
	atCap := good
	atCap.Time = maxKeyDerivationTime
	if _, err := passwordCipher("pw", &atCap); err != nil {
		t.Errorf("time at the cap must be accepted: %v", err)
	}
}

func TestSecretCodecOpenErrors(t *testing.T) {
	installBackupKey(t)
	plain := secretCodec{}
	var text string
	if err := plain.open(nil, &text); !errors.Is(err, ErrBackupInvalid) {
		t.Errorf("missing secret: %v", err)
	}
	if err := plain.open(SecretValue(`{not json`), &text); !errors.Is(err, ErrBackupInvalid) {
		t.Errorf("undecodable secret: %v", err)
	}
	current, err := credentialcipher.Current()
	if err != nil {
		t.Fatalf("current cipher: %v", err)
	}
	sealing := secretCodec{cipher: current}
	if err := sealing.open(SecretValue(`{"plain":"object"}`), &text); !errors.Is(err, ErrBackupInvalid) {
		t.Errorf("unsealed secret in a sealed backup: %v", err)
	}
	if err := sealing.open(SecretValue(`"llmr-enc:v1:AAAA"`), &text); !errors.Is(err, ErrBackupInvalid) {
		t.Errorf("tampered secret: %v", err)
	}
	sealed, err := sealing.seal("value")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if err := sealing.open(sealed, &text); err != nil || text != "value" {
		t.Errorf("round trip: %q %v", text, err)
	}
}

func TestImportSecretsRejectsUnknownMode(t *testing.T) {
	if _, err := importSecrets(SecretsManifest{Mode: SecretsMode("rot13")}, ""); !errors.Is(err, ErrBackupInvalid) {
		t.Fatalf("want ErrBackupInvalid, got %v", err)
	}
}

func TestReadBackupArchiveRejectsMalformedFiles(t *testing.T) {
	installBackupKey(t)
	validManifest := func(change func(*Manifest)) Manifest {
		manifest := Manifest{Format: backupFormat, Version: backupFormatVersion, Sections: []Section{SectionSettings}, Secrets: SecretsManifest{Mode: SecretsNone}}
		if change != nil {
			change(&manifest)
		}
		return manifest
	}
	cases := map[string][]byte{
		"not a zip":        []byte("plain text"),
		"empty archive":    buildZip(t, nil),
		"no data":          buildZip(t, map[string]any{manifestFileName: validManifest(nil)}),
		"bad format name":  buildZip(t, map[string]any{manifestFileName: validManifest(func(m *Manifest) { m.Format = "other" }), dataFileName: archiveData{}}),
		"version zero":     buildZip(t, map[string]any{manifestFileName: validManifest(func(m *Manifest) { m.Version = 0 }), dataFileName: archiveData{}}),
		"future version":   buildZip(t, map[string]any{manifestFileName: validManifest(func(m *Manifest) { m.Version = backupFormatVersion + 1 }), dataFileName: archiveData{}}),
		"unknown section":  buildZip(t, map[string]any{manifestFileName: validManifest(func(m *Manifest) { m.Sections = []Section{"bogus"} }), dataFileName: archiveData{}}),
		"corrupt manifest": buildRawZip(t, map[string]string{manifestFileName: "{", dataFileName: "{}"}),
		"corrupt data":     buildRawZip(t, map[string]string{manifestFileName: mustJSON(t, validManifest(nil)), dataFileName: "["}),
		"provider no id": buildZip(t, map[string]any{
			manifestFileName: validManifest(nil),
			dataFileName:     archiveData{Providers: []providerEntry{{Provider: &models.ProviderInstance{}}}},
		}),
	}
	for name, archive := range cases {
		if _, err := readBackupArchive(archive, ""); !errors.Is(err, ErrBackupInvalid) {
			t.Errorf("%s: want ErrBackupInvalid, got %v", name, err)
		}
	}
	for _, version := range []int{1, backupFormatVersion} {
		archive := buildZip(t, map[string]any{manifestFileName: validManifest(func(m *Manifest) { m.Version = version }), dataFileName: archiveData{}})
		if _, err := readBackupArchive(archive, ""); err != nil {
			t.Errorf("version %d must import: %v", version, err)
		}
	}
}

func TestReadBackupArchiveRefusesOversizedEntries(t *testing.T) {
	archive := buildRawZip(t, map[string]string{
		manifestFileName: mustJSON(t, Manifest{Format: backupFormat, Version: backupFormatVersion, Secrets: SecretsManifest{Mode: SecretsNone}}),
		dataFileName:     "[" + strings.Repeat(" ", maxArchiveEntryBytes+1) + "]",
	})
	if _, err := readBackupArchive(archive, ""); !errors.Is(err, ErrBackupInvalid) || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("want an oversized entry error, got %v", err)
	}
}

func TestPluginWithoutSourceOrRepositoryIsInvalid(t *testing.T) {
	archive := buildZip(t, map[string]any{
		manifestFileName: Manifest{Format: backupFormat, Version: backupFormatVersion, Sections: []Section{SectionPlugins}, Secrets: SecretsManifest{Mode: SecretsNone}},
		dataFileName:     archiveData{Plugins: []pluginEntry{{ID: "author/plugin"}}},
	})
	if _, err := readBackupArchive(archive, ""); !errors.Is(err, ErrBackupInvalid) || !strings.Contains(err.Error(), "author/plugin") {
		t.Fatalf("want an error naming the plugin, got %v", err)
	}
}

func TestPluginSourceTravelsAsArchiveEntry(t *testing.T) {
	installBackupKey(t)
	content := sampleBackupContent(SecretsPlain)
	content.sections = []Section{SectionPlugins}
	content.plugins = []backupPlugin{{entry: pluginEntry{ID: "author/hand-made"}, source: []byte("-- lua source")}}
	codec, manifest, err := newExportSecrets(SecretsPlain, "")
	if err != nil {
		t.Fatalf("secrets: %v", err)
	}
	archive, err := writeBackupArchive(content, codec, manifest)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := readEntry(t, archive, "plugins/"+PluginSourceFileName("author/hand-made")); string(got) != "-- lua source" {
		t.Fatalf("source entry: %q", got)
	}
	read, err := readBackupArchive(archive, "")
	if err != nil || len(read.plugins) != 1 || string(read.plugins[0].source) != "-- lua source" {
		t.Fatalf("read back: %+v %v", read, err)
	}
}

func TestOrderedSectionsKeepsRestoreOrderAndDropsUnknown(t *testing.T) {
	got := orderedSections([]Section{SectionTokens, "bogus", SectionSettings, SectionTokens, SectionProviders})
	want := []Section{SectionSettings, SectionProviders, SectionTokens}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if empty := orderedSections(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("no sections must yield an empty non-nil list, got %#v", empty)
	}
}

func TestSectionRequirementsReferenceEarlierSectionsOnly(t *testing.T) {
	position := map[Section]int{}
	for index, section := range sectionOrder {
		position[section] = index
	}
	for section, needs := range sectionRequirements {
		for _, need := range needs {
			if position[need] >= position[section] {
				t.Errorf("%s requires %s, which restores later", section, need)
			}
		}
	}
	for _, secret := range secretSections {
		if _, ok := position[secret]; !ok {
			t.Errorf("secret section %s is not in the restore order", secret)
		}
	}
}

func TestPluginSourceFileName(t *testing.T) {
	if got := PluginSourceFileName("author/name"); got != "author/name.lua" {
		t.Fatalf("got %q", got)
	}
}

func buildZip(t *testing.T, entries map[string]any) []byte {
	t.Helper()
	raw := map[string]string{}
	for name, value := range entries {
		raw[name] = mustJSON(t, value)
	}
	return buildRawZip(t, raw)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(encoded)
}

func buildRawZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, content := range entries {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create entry: %v", err)
		}
		if _, err := file.Write([]byte(content)); err != nil {
			t.Fatalf("write entry: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buffer.Bytes()
}

func readEntry(t *testing.T, archive []byte, name string) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	for _, file := range reader.File {
		if file.Name != name {
			continue
		}
		content, err := readArchiveEntry(file)
		if err != nil {
			t.Fatalf("read entry: %v", err)
		}
		return content
	}
	t.Fatalf("archive has no entry %q", name)
	return nil
}
