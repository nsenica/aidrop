package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	volumeSchemaVersion = 2
	legacyProjectsName  = "projects"
	revisionNamespace   = "v2"
	schemaInitializing  = "initializing"
	schemaImporting     = "importing"
	schemaReady         = "ready"
	initSchemaTemp      = ".aidrop-init.tmp"
	importSchemaTemp    = ".aidrop-import.tmp"
)

var ErrVolumeSchema = errors.New("incompatible or incomplete storage volume")

// The schema lives at the path the legacy binary requires to be a directory.
// A regular file there prevents the legacy binary from reaching its recovery.
type volumeSchema struct {
	Version      int    `json:"version"`
	State        string `json:"state"`
	LegacySHA256 string `json:"legacy_sha256,omitempty"`
}

// OpenV2 initializes an empty data directory or opens a complete v2 volume.
func OpenV2(dataDir string) (*Repository, error) {
	return openV2(dataDir, nil)
}

func openV2(dataDir string, failpoint func(string) error) (*Repository, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("data directory must not be empty")
	}
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := createDataDirectory(dataDir); err != nil {
		return nil, fmt.Errorf("prepare data directory: %w", err)
	}
	dataDir, err = filepath.EvalSymlinks(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	r, err := lockV2(dataDir, failpoint)
	if err != nil {
		return nil, err
	}
	if err := r.openServingCatalog(); err != nil {
		_ = r.Close()
		return nil, fmt.Errorf("open v2 catalog: %w", err)
	}
	return r, nil
}

// If startup creates the data directory, persist its entry in each newly
// created parent before a publication can succeed.
func createDataDirectory(path string) error {
	err := os.Mkdir(path, 0o750)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	parent := filepath.Dir(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := createDataDirectory(parent); err != nil {
			return err
		}
		err = os.Mkdir(path, 0o750)
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return syncDirectory(parent)
}

func lockV2(dataDir string, failpoint func(string) error) (*Repository, error) {
	if err := requireRevisionDirectory(dataDir); err != nil {
		return nil, err
	}
	volume, err := os.Open(dataDir)
	if err != nil {
		return nil, fmt.Errorf("open data directory: %w", err)
	}
	if err := lockRevisionVolume(volume); err != nil {
		_ = volume.Close()
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	return &Repository{
		projectsDir: filepath.Join(dataDir, revisionNamespace, "projects"),
		locks:       make(map[string]*artifactLock),
		failpoint:   failpoint,
		volume:      volume,
	}, nil
}

func (r *Repository) volumeSchema() (volumeSchema, error) {
	path := filepath.Join(r.volume.Name(), legacyProjectsName)
	body, err := readRegularRevisionFile(path)
	if err != nil {
		if errors.Is(err, ErrCorrupt) {
			return volumeSchema{}, fmt.Errorf("%w: %s must be a v2 marker file. Migrate legacy volumes into a separate data directory", ErrVolumeSchema, path)
		}
		return volumeSchema{}, err
	}
	var schema volumeSchema
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&schema); err != nil || !json.Valid(body) || !schema.valid() {
		return volumeSchema{}, fmt.Errorf("%w: invalid or unsupported schema marker %s", ErrVolumeSchema, path)
	}
	return schema, nil
}

func (s volumeSchema) valid() bool {
	if s.Version != volumeSchemaVersion {
		return false
	}
	switch s.State {
	case schemaInitializing:
		return s.LegacySHA256 == ""
	case schemaImporting:
		return validSHA256(s.LegacySHA256)
	case schemaReady:
		return s.LegacySHA256 == "" || validSHA256(s.LegacySHA256)
	default:
		return false
	}
}

func (r *Repository) openServingCatalog() error {
	schema, err := r.volumeSchema()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := r.requireUnclaimedVolume(initSchemaTemp); err != nil {
			return err
		}
		schema = volumeSchema{Version: volumeSchemaVersion, State: schemaInitializing}
		if err := r.writeVolumeSchema(schema, initSchemaTemp); err != nil {
			return err
		}
	case err != nil:
		return err
	case schema.State == schemaImporting:
		return fmt.Errorf("%w: resume the offline migration before starting AI Drop", ErrVolumeSchema)
	}

	if schema.State == schemaInitializing {
		if err := r.prepareVolumeCatalog(); err != nil {
			return err
		}
		entries, err := os.ReadDir(r.projectsDir)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("%w: unfinished initialization has a nonempty catalog", ErrVolumeSchema)
		}
		schema.State = schemaReady
		if err := r.writeVolumeSchema(schema, initSchemaTemp); err != nil {
			return err
		}
	}
	return r.openReadyCatalog()
}

func (r *Repository) requireUnclaimedVolume(ownTemp string) error {
	entries, err := os.ReadDir(r.volume.Name())
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != ownTemp || !entry.Type().IsRegular() {
			return fmt.Errorf("%w: data directory without a schema marker must be empty", ErrVolumeSchema)
		}
	}
	return nil
}

func (r *Repository) writeVolumeSchema(schema volumeSchema, tempName string) error {
	root := r.volume.Name()
	temp := filepath.Join(root, tempName)
	// Only the matching initialization or migration may discard its staging file.
	if _, err := inspectRegularRevisionFile(temp); err == nil {
		if err := os.Remove(temp); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeRevisionJSON(temp, schema); err != nil {
		return fmt.Errorf("stage volume schema: %w", err)
	}
	if err := os.Rename(temp, filepath.Join(root, legacyProjectsName)); err != nil {
		return fmt.Errorf("publish volume schema: %w", err)
	}
	return syncDirectory(root)
}

func (r *Repository) prepareVolumeCatalog() error {
	// Settle a pending marker observed after an interrupted rename before writing v2 data.
	if err := syncDirectory(r.volume.Name()); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(r.projectsDir), r.projectsDir} {
		if err := makeRevisionDirectory(dir); err != nil {
			return err
		}
	}
	if err := syncDirectory(filepath.Dir(r.projectsDir)); err != nil {
		return err
	}
	return syncDirectory(r.volume.Name())
}

func (r *Repository) requireVolumeCatalog() error {
	for _, dir := range []string{filepath.Dir(r.projectsDir), r.projectsDir} {
		if err := requireRevisionDirectory(dir); err != nil {
			return fmt.Errorf("%w: %v", ErrVolumeSchema, err)
		}
	}
	return nil
}

func (r *Repository) openReadyCatalog() error {
	if err := r.requireVolumeCatalog(); err != nil {
		return err
	}
	// A ready marker observed after a failed final sync must be durable before serving.
	if err := syncDirectory(r.volume.Name()); err != nil {
		return err
	}
	return r.recoverRevisions()
}
