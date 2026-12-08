package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

type legacyProject struct {
	Slug      string
	Artifacts []legacyArtifact
}

type legacyArtifact struct {
	metadataRecord
	SourceSHA256 string
}

type legacyZIPExtractor func([]byte) (entryPoint string, files map[string][]byte, err error)

// MigrateLegacy imports the committed current catalog while the legacy writer
// is stopped. Both roots must exist. extractZIP validates and expands the
// committed archive for comparison with the legacy extracted tree.
func MigrateLegacy(source, destination string, extractZIP func([]byte) (string, map[string][]byte, error)) error {
	return migrateLegacy(source, destination, extractZIP, nil)
}

func migrateLegacy(source, destination string, extractZIP legacyZIPExtractor, failpoint func(string) error) error {
	source, destination, err := migrationRoots(source, destination)
	if err != nil {
		return err
	}
	legacy := &Repository{projectsDir: filepath.Join(source, legacyProjectsName)}
	catalog, err := legacy.readLegacyCatalog(extractZIP)
	if err != nil {
		return fmt.Errorf("read legacy catalog: %w", err)
	}
	body, err := json.Marshal(catalog)
	if err != nil {
		return err
	}
	sourceDigest := sha256Hex(body)

	r, err := lockV2(destination, failpoint)
	if err != nil {
		return err
	}
	defer r.Close()
	schema, err := r.volumeSchema()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := r.requireUnclaimedVolume(importSchemaTemp); err != nil {
			return err
		}
		schema = volumeSchema{Version: volumeSchemaVersion, State: schemaImporting, LegacySHA256: sourceDigest}
		if err := r.writeVolumeSchema(schema, importSchemaTemp); err != nil {
			return err
		}
	case err != nil:
		return err
	case schema.LegacySHA256 != sourceDigest:
		return fmt.Errorf("%w: destination belongs to a different legacy snapshot or a fresh installation", ErrVolumeSchema)
	case schema.State == schemaReady:
		// A repeated command after cutover must never write to the live catalog.
		if err := r.requireVolumeCatalog(); err != nil {
			return err
		}
		if _, err := r.planCatalogRecovery(); err != nil {
			return fmt.Errorf("verify completed migration: %w", err)
		}
		return syncDirectory(destination)
	}

	if err := r.prepareVolumeCatalog(); err != nil {
		return err
	}
	if err := r.recoverRevisions(); err != nil {
		return fmt.Errorf("recover interrupted migration: %w", err)
	}
	for _, project := range catalog {
		projectDir := filepath.Join(r.projectsDir, project.Slug)
		if err := makeRevisionDirectory(projectDir); err != nil {
			return err
		}
		if err := r.preserveProjectBeforeArtifactDelete(projectDir); err != nil {
			return err
		}
		for _, artifact := range project.Artifacts {
			input, err := legacy.readLegacyPublication(artifact.metadataRecord, extractZIP)
			if err == nil && sha256Hex(input.Source) != artifact.SourceSHA256 {
				err = fmt.Errorf("%w: legacy source changed during migration", ErrCorrupt)
			}
			if err == nil {
				err = r.importLegacyPublication(artifact, input)
			}
			if err != nil {
				return fmt.Errorf("import %s/%s: %w", project.Slug, artifact.Artifact, err)
			}
		}
	}
	// Include empty projects in the durable catalog before the final schema switch.
	if err := syncDirectory(r.projectsDir); err != nil {
		return err
	}
	if err := r.verifyImportedCatalog(catalog); err != nil {
		return err
	}
	schema.State = schemaReady
	return r.writeVolumeSchema(schema, importSchemaTemp)
}

func migrationRoots(source, destination string) (string, string, error) {
	if source == "" || destination == "" {
		return "", "", errors.New("source and destination directories are required")
	}
	canonical := func(path string) (string, error) {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		return filepath.Abs(resolved)
	}
	source, err := canonical(source)
	if err != nil {
		return "", "", fmt.Errorf("resolve legacy source: %w", err)
	}
	destination, err = canonical(destination)
	if err != nil {
		return "", "", fmt.Errorf("resolve destination: %w", err)
	}
	for _, pair := range [][2]string{{source, destination}, {destination, source}} {
		root, err := os.Stat(pair[0])
		if err != nil {
			return "", "", err
		}
		if !root.IsDir() {
			return "", "", fmt.Errorf("%s is not a directory", pair[0])
		}
		// Compare directory identity as well as resolving symlinks so a
		// second mount of the same volume cannot be its own destination.
		for path := pair[1]; ; path = filepath.Dir(path) {
			parent, err := os.Stat(path)
			if err != nil {
				return "", "", err
			}
			if os.SameFile(root, parent) {
				return "", "", errors.New("source and destination must be separate, non-nested data directories")
			}
			if path == filepath.Dir(path) {
				break
			}
		}
	}
	return source, destination, nil
}

func (r *Repository) readLegacyCatalog(extractZIP legacyZIPExtractor) ([]legacyProject, error) {
	if err := requireRevisionDirectory(r.projectsDir); err != nil {
		return nil, err
	}
	projects, err := os.ReadDir(r.projectsDir)
	if err != nil {
		return nil, err
	}
	var catalog []legacyProject
	for _, project := range projects {
		if ValidateSlug(project.Name()) != nil {
			continue // Outside the legacy catalog, including deletion tombstones.
		}
		projectDir := filepath.Join(r.projectsDir, project.Name())
		if err := requireRevisionDirectory(projectDir); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(projectDir)
		if err != nil {
			return nil, err
		}
		item := legacyProject{Slug: project.Name()}
		for _, entry := range entries {
			if ValidateSlug(entry.Name()) != nil {
				continue
			}
			artifactDir := filepath.Join(projectDir, entry.Name())
			if err := requireRevisionDirectory(artifactDir); err != nil {
				return nil, err
			}
			var record metadataRecord
			if err := readRevisionJSON(filepath.Join(artifactDir, "metadata.json"), &record); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue // Legacy storage has no committed artifact without metadata.json.
				}
				return nil, fmt.Errorf("%s/%s: %w", item.Slug, entry.Name(), err)
			}
			if err := validateRecord(item.Slug, entry.Name(), record); err != nil {
				return nil, err
			}
			input, err := r.readLegacyPublication(record, extractZIP)
			if err != nil {
				return nil, fmt.Errorf("%s/%s: %w", item.Slug, entry.Name(), err)
			}
			item.Artifacts = append(item.Artifacts, legacyArtifact{metadataRecord: record, SourceSHA256: sha256Hex(input.Source)})
		}
		catalog = append(catalog, item)
	}
	return catalog, nil
}

func (r *Repository) readLegacyPublication(record metadataRecord, extractZIP legacyZIPExtractor) (NewArtifact, error) {
	dir := r.payloadDir(record.Project, record.Artifact, record.PayloadID)
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := requireRevisionDirectory(path); err != nil {
			return NewArtifact{}, err
		}
	}
	sourcePath := filepath.Join(dir, "source")
	info, err := inspectRegularRevisionFile(sourcePath)
	if err != nil {
		return NewArtifact{}, requireRevisionPath(err)
	}
	if info.Size() != record.Size {
		return NewArtifact{}, fmt.Errorf("%w: legacy source size does not match metadata", ErrCorrupt)
	}
	source, err := os.ReadFile(sourcePath)
	if err != nil {
		return NewArtifact{}, requireRevisionPath(err)
	}
	if int64(len(source)) != record.Size {
		return NewArtifact{}, fmt.Errorf("%w: legacy source size does not match metadata", ErrCorrupt)
	}
	input := NewArtifact{Project: record.Project, Artifact: record.Artifact, Format: record.Format, Source: source, EntryPoint: record.EntryPoint}
	if record.Format == FormatZIP {
		if extractZIP == nil {
			return NewArtifact{}, errors.New("migration requires a ZIP validator")
		}
		entryPoint, files, err := extractZIP(source)
		if err != nil {
			return NewArtifact{}, fmt.Errorf("%w: invalid legacy ZIP: %v", ErrCorrupt, err)
		}
		if entryPoint != record.EntryPoint {
			return NewArtifact{}, fmt.Errorf("%w: legacy ZIP entry point does not match archive", ErrCorrupt)
		}
		if err := verifyRevisionSite(filepath.Join(dir, "site"), describeSite(files)); err != nil {
			return NewArtifact{}, err
		}
		input.SiteFiles = files
	}
	return input, nil
}

func (r *Repository) importLegacyPublication(artifact legacyArtifact, input NewArtifact) error {
	head, index, err := r.readRevisionIndex(input.Project, input.Artifact)
	if err == nil {
		// Recovery checked the committed payload before this verified retry.
		record, err := r.readRevisionManifest(input.Project, input.Artifact, head, head.Latest)
		if err != nil {
			return err
		}
		if len(index.IDs) != 1 || !sameLegacyMetadata(record.Metadata, artifact.Metadata) ||
			record.revision.SourceSHA256 != artifact.SourceSHA256 || !maps.Equal(record.revision.Files, describeSite(input.SiteFiles)) {
			return fmt.Errorf("%w: committed import differs from legacy snapshot", ErrCorrupt)
		}
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	artifactID, err := newPayloadID()
	if err != nil {
		return err
	}
	revision, err := newRevision(artifact.Metadata, artifactID, input)
	if err != nil {
		return err
	}
	head = revisionHead{ArtifactID: artifactID, Latest: revision.RevisionID}
	index = revisionIndex{ArtifactID: artifactID, IDs: []string{revision.RevisionID}}
	projectDir := filepath.Join(r.projectsDir, input.Project)
	return r.commitRevision(projectDir, filepath.Join(projectDir, input.Artifact), head, index, revision, input)
}

func sameLegacyMetadata(a, b Metadata) bool {
	a.CreatedAt, b.CreatedAt = a.CreatedAt.UTC(), b.CreatedAt.UTC()
	a.ModifiedAt, b.ModifiedAt = a.ModifiedAt.UTC(), b.ModifiedAt.UTC()
	a.ArtifactID, a.RevisionID, a.SourceSHA256 = "", "", ""
	return a == b
}

func (r *Repository) verifyImportedCatalog(catalog []legacyProject) error {
	if err := r.recoverRevisions(); err != nil {
		return fmt.Errorf("verify imported payloads: %w", err)
	}
	projects, err := r.ListProjects()
	if err != nil {
		return err
	}
	if !slices.Equal(projects, projectSlugs(catalog)) {
		return fmt.Errorf("%w: imported project inventory differs from legacy snapshot", ErrCorrupt)
	}
	for _, project := range catalog {
		artifacts, err := r.ListArtifacts(project.Slug)
		if err != nil {
			return err
		}
		if len(artifacts) != len(project.Artifacts) {
			return fmt.Errorf("%w: imported artifact inventory differs for project %s", ErrCorrupt, project.Slug)
		}
	}
	return nil
}

func projectSlugs(catalog []legacyProject) []string {
	slugs := make([]string, 0, len(catalog))
	for _, project := range catalog {
		slugs = append(slugs, project.Slug)
	}
	return slugs
}
