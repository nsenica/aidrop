package storage

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func legacyMigrationFixture(t *testing.T) (source, destination string) {
	t.Helper()
	source, destination = t.TempDir(), t.TempDir()
	r, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, artifact := range []string{"first", "second"} {
		if _, err := r.Create(NewArtifact{
			Project: "fixture", Artifact: artifact, Format: FormatHTML, Source: []byte(artifact),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return source, destination
}

func TestMigrationRecoversInterruptedImport(t *testing.T) {
	source, destination := legacyMigrationFixture(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMigrationExitProbe$")
	cmd.Env = append(os.Environ(), "AIDROP_MIGRATION_TEST_SOURCE="+source, "AIDROP_MIGRATION_TEST_DESTINATION="+destination)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("interrupted import: %v\n%s", err, output)
	}
	partial := filepath.Join(destination, revisionNamespace, "projects", "fixture")
	head := filepath.Join(partial, "first", revisionHeadName)
	first, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := filepath.Glob(filepath.Join(partial, "second", revisionStagePrefix+"*"))
	if err != nil || len(staged) != 1 {
		t.Fatalf("expected a staged second revision: %v, %v", staged, err)
	}
	if r, err := OpenV2(destination); !errors.Is(err, ErrVolumeSchema) {
		if r != nil {
			_ = r.Close()
		}
		t.Fatalf("opened an interrupted import: %v", err)
	}
	if _, err := os.Stat(staged[0]); err != nil {
		t.Fatalf("serving startup touched recovery evidence: %v", err)
	}

	if err := MigrateLegacy(source, destination, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(head); err != nil || string(first) != string(got) {
		t.Fatalf("retry changed the first committed head: %s (%v)", got, err)
	}
	if _, err := os.Stat(staged[0]); !os.IsNotExist(err) {
		t.Fatalf("migration retry did not reclaim staging: %v", err)
	}
	r := openTestV2(t, destination)
	for _, artifact := range []string{"first", "second"} {
		ids, err := r.ListRevisionIDs("fixture", artifact)
		if err != nil || len(ids) != 1 {
			t.Fatalf("%s revision IDs = %v, %v", artifact, ids, err)
		}
		if _, body, err := r.GetRevision("fixture", artifact, ids[0]); err != nil || string(body) != artifact {
			t.Fatalf("%s body = %q, %v", artifact, body, err)
		}
	}
}

func TestMigrationExitProbe(t *testing.T) {
	source := os.Getenv("AIDROP_MIGRATION_TEST_SOURCE")
	if source == "" {
		t.Skip("subprocess only")
	}
	calls := 0
	err := migrateLegacy(source, os.Getenv("AIDROP_MIGRATION_TEST_DESTINATION"), nil, func(point string) error {
		if point == failAfterRevisionIndex {
			calls++
			if calls == 2 {
				os.Exit(42)
			}
		}
		return nil
	})
	t.Fatalf("expected interruption, migration returned %v", err)
}

func TestMigrationDiskFullBindsRetryToOriginalSnapshot(t *testing.T) {
	source, destination := legacyMigrationFixture(t)
	calls := 0
	err := migrateLegacy(source, destination, nil, func(point string) error {
		if point == failRevisionSourceWrite {
			calls++
			if calls == 2 {
				return syscall.ENOSPC
			}
		}
		return nil
	})
	if !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "fixture/second") {
		t.Fatalf("disk-full result: %v", err)
	}
	if _, err := OpenV2(destination); !errors.Is(err, ErrVolumeSchema) {
		t.Fatalf("serve after disk-full error: %v", err)
	}
	recordRepo := &Repository{projectsDir: filepath.Join(source, legacyProjectsName)}
	record, err := recordRepo.readRecord("fixture", "second")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(recordRepo.payloadDir("fixture", "second", record.PayloadID), "source")
	writeRevisionFixture(t, path, []byte("SECOND")) // Same size, different snapshot.
	if err := MigrateLegacy(source, destination, nil); !errors.Is(err, ErrVolumeSchema) {
		t.Fatalf("retry with changed source: %v", err)
	}
	writeRevisionFixture(t, path, []byte("second"))
	if err := MigrateLegacy(source, destination, nil); err != nil {
		t.Fatal(err)
	}
}

func TestV2SchemaRejectsBeforeRecovery(t *testing.T) {
	for name, marker := range map[string]string{
		"missing": "", "malformed": "{", "unstated": `{"version":2}`,
		"future": `{"version":3,"state":"ready"}`, "importing": `{"version":2,"state":"importing","legacy_sha256":"` + strings.Repeat("a", 64) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			schema := filepath.Join(dir, legacyProjectsName)
			if marker != "" {
				writeRevisionFixture(t, schema, []byte(marker))
			}
			tombstone := filepath.Join(dir, revisionNamespace, "projects", deletionPrefix+strings.Repeat("a", 32))
			if err := os.MkdirAll(tombstone, 0o750); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenV2(dir); !errors.Is(err, ErrVolumeSchema) {
				t.Fatalf("open %s schema: %v", name, err)
			}
			if _, err := os.Stat(tombstone); err != nil {
				t.Fatalf("schema rejection touched recovery evidence: %v", err)
			}
		})
	}
	t.Run("ready without catalog", func(t *testing.T) {
		dir := t.TempDir()
		writeRevisionFixture(t, filepath.Join(dir, legacyProjectsName), []byte(`{"version":2,"state":"ready"}`))
		if _, err := OpenV2(dir); !errors.Is(err, ErrVolumeSchema) {
			t.Fatalf("open without catalog: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, revisionNamespace)); !os.IsNotExist(err) {
			t.Fatalf("startup wrote a new catalog: %v", err)
		}
	})
}

func TestMigrationRejectsAliasedOrNestedRoots(t *testing.T) {
	source, destination := legacyMigrationFixture(t)
	alias := filepath.Join(destination, "alias")
	if err := os.Symlink(source, alias); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{source, alias, filepath.Join(source, legacyProjectsName), filepath.Dir(source)} {
		if err := MigrateLegacy(source, dir, nil); err == nil || !strings.Contains(err.Error(), "separate, non-nested") {
			t.Fatalf("accepted overlapping root %s: %v", dir, err)
		}
	}
}
