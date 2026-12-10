package vehicles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/storage"
)

var errSuspendedMedia = apperror.Forbidden("Suspended listings cannot be changed; contact support")

// storedFile is a file written to storage but not yet committed to the DB.
type storedFile struct {
	key         string
	contentType string
	size        int64
}

// put validates one uploaded file by content sniffing and writes it to storage.
func (s *Service) put(ctx context.Context, fh *multipart.FileHeader, vis storage.Visibility, prefix string, maxBytes int64,
	kind func(string) (storage.FileKind, bool), allowed string) (*storedFile, error) {

	field := "file"
	if fh.Size > maxBytes {
		return nil, apperror.Validation(map[string][]string{field: {fmt.Sprintf("%s is larger than %d MB", fh.Filename, maxBytes>>20)}})
	}
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sniffed, err := storage.Sniff(f)
	if err != nil {
		return nil, err
	}
	k, ok := kind(sniffed)
	if !ok {
		return nil, apperror.Validation(map[string][]string{field: {fmt.Sprintf("%s has unsupported type %s; allowed: %s", fh.Filename, sniffed, allowed)}})
	}
	key := storage.NewKey(prefix, k.Ext)
	if err := s.store.Put(ctx, vis, key, io.LimitReader(f, maxBytes+1)); err != nil {
		return nil, err
	}
	return &storedFile{key: key, contentType: k.ContentType, size: fh.Size}, nil
}

func (s *Service) cleanup(ctx context.Context, vis storage.Visibility, files []*storedFile) {
	for _, f := range files {
		if err := s.store.Delete(ctx, vis, f.key); err != nil {
			slog.WarnContext(ctx, "storage cleanup failed", "key", f.key, "error", err)
		}
	}
}

// ---------------------------------------------------------------- images

// UploadImages adds images to a vehicle (PRD §15: validated type and size, unique keys).
func (s *Service) UploadImages(ctx context.Context, p *middleware.Principal, id string, files []*multipart.FileHeader) ([]ImageResponse, error) {
	if len(files) == 0 {
		return nil, apperror.Validation(map[string][]string{"images": {"Attach at least one image"}})
	}
	v, err := s.manageable(ctx, s.db, p, id, false)
	if err != nil {
		return nil, err
	}
	if v.Status == StatusSuspended && !isAdmin(p) {
		return nil, errSuspendedMedia
	}
	existing, err := countRows(ctx, s.db, `SELECT count(*) FROM vehicle_images WHERE vehicle_id = $1`, id)
	if err != nil {
		return nil, err
	}
	if existing+len(files) > maxImagesPerVehicle {
		return nil, apperror.Validation(map[string][]string{"images": {fmt.Sprintf("A vehicle can have at most %d images (currently %d)", maxImagesPerVehicle, existing)}})
	}

	var stored []*storedFile
	for _, fh := range files {
		sf, err := s.put(ctx, fh, storage.Public, "vehicles/"+id+"/images", maxImageBytes, storage.ImageKind, "JPEG, PNG, WebP")
		if err != nil {
			s.cleanup(ctx, storage.Public, stored)
			return nil, err
		}
		stored = append(stored, sf)
	}

	err = database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := s.manageable(ctx, tx, p, id, true); err != nil { // serialize concurrent uploads
			return err
		}
		var hasPrimary bool
		var nextOrder int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(is_primary), false), COALESCE(max(sort_order) + 1, 0)
			FROM vehicle_images WHERE vehicle_id = $1`, id).Scan(&hasPrimary, &nextOrder); err != nil {
			return err
		}
		for i, sf := range stored {
			primary := !hasPrimary && i == 0
			if _, err := tx.Exec(ctx, `
				INSERT INTO vehicle_images (vehicle_id, storage_key, content_type, size_bytes, is_primary, sort_order)
				VALUES ($1, $2, $3, $4, $5, $6)`, id, sf.key, sf.contentType, sf.size, primary, nextOrder+i); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.cleanup(ctx, storage.Public, stored)
		return nil, err
	}
	images, err := listImages(ctx, s.db, id)
	return toImageResponses(images, s.store), err
}

func (s *Service) DeleteImage(ctx context.Context, p *middleware.Principal, id, imageID string) error {
	var key string
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		v, err := s.manageable(ctx, tx, p, id, true)
		if err != nil {
			return err
		}
		if v.Status == StatusSuspended && !isAdmin(p) {
			return errSuspendedMedia
		}
		var wasPrimary bool
		err = tx.QueryRow(ctx, `DELETE FROM vehicle_images WHERE id = $1 AND vehicle_id = $2 RETURNING storage_key, is_primary`,
			imageID, id).Scan(&key, &wasPrimary)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperror.NotFound("Image not found")
		}
		if err != nil {
			return err
		}
		// A published listing must keep at least one image.
		if v.Status == StatusApproved || v.Status == StatusPendingApproval {
			n, err := countRows(ctx, tx, `SELECT count(*) FROM vehicle_images WHERE vehicle_id = $1`, id)
			if err != nil {
				return err
			}
			if n == 0 {
				return apperror.Conflict("A " + strings.ReplaceAll(v.Status, "_", " ") + " listing must keep at least one image")
			}
		}
		if wasPrimary {
			_, err = tx.Exec(ctx, `UPDATE vehicle_images SET is_primary = true WHERE id = (
				SELECT id FROM vehicle_images WHERE vehicle_id = $1 ORDER BY sort_order, created_at LIMIT 1)`, id)
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := s.store.Delete(ctx, storage.Public, key); err != nil {
		slog.WarnContext(ctx, "delete image file failed", "key", key, "error", err)
	}
	return nil
}

func (s *Service) SetPrimaryImage(ctx context.Context, p *middleware.Principal, id, imageID string) ([]ImageResponse, error) {
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := s.manageable(ctx, tx, p, id, true); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM vehicle_images WHERE id = $1 AND vehicle_id = $2)`, imageID, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperror.NotFound("Image not found")
		}
		if _, err := tx.Exec(ctx, `UPDATE vehicle_images SET is_primary = false WHERE vehicle_id = $1 AND is_primary`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE vehicle_images SET is_primary = true WHERE id = $1`, imageID)
		return err
	})
	if err != nil {
		return nil, err
	}
	images, err := listImages(ctx, s.db, id)
	return toImageResponses(images, s.store), err
}

// ---------------------------------------------------------------- documents

var documentTypes = []string{"registration", "insurance", "pollution", "other"}

// UploadDocument stores a private document (registration, insurance, ...).
func (s *Service) UploadDocument(ctx context.Context, p *middleware.Principal, id, docType string, fh *multipart.FileHeader) (*DocumentResponse, error) {
	fields := map[string][]string{}
	if !contains(documentTypes, docType) {
		fields["document_type"] = []string{"Must be one of: " + strings.Join(documentTypes, ", ")}
	}
	if fh == nil {
		fields["file"] = []string{"Attach a file"}
	}
	if len(fields) > 0 {
		return nil, apperror.Validation(fields)
	}
	v, err := s.manageable(ctx, s.db, p, id, false)
	if err != nil {
		return nil, err
	}
	if v.Status == StatusSuspended && !isAdmin(p) {
		return nil, errSuspendedMedia
	}
	sf, err := s.put(ctx, fh, storage.Private, "vehicles/"+id+"/documents", maxDocumentBytes, storage.DocumentKind, "PDF, JPEG, PNG")
	if err != nil {
		return nil, err
	}
	d, err := scanDocument(s.db.QueryRow(ctx, `
		INSERT INTO vehicle_documents (vehicle_id, document_type, storage_key, original_filename, content_type, size_bytes)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+documentColumns,
		id, docType, sf.key, cleanFilename(fh.Filename), sf.contentType, sf.size))
	if err != nil {
		s.cleanup(ctx, storage.Private, []*storedFile{sf})
		return nil, err
	}
	resp := toDocumentResponse(d)
	return &resp, nil
}

func (s *Service) ListDocuments(ctx context.Context, p *middleware.Principal, id string) ([]DocumentResponse, error) {
	if _, err := s.manageable(ctx, s.db, p, id, false); err != nil {
		return nil, err
	}
	docs, err := listDocuments(ctx, s.db, id)
	out := make([]DocumentResponse, 0, len(docs))
	for _, d := range docs {
		out = append(out, toDocumentResponse(d))
	}
	return out, err
}

// OpenDocument streams a private document to its owner or an admin only.
func (s *Service) OpenDocument(ctx context.Context, p *middleware.Principal, id, docID string) (*Document, io.ReadCloser, error) {
	if _, err := s.manageable(ctx, s.db, p, id, false); err != nil {
		return nil, nil, err
	}
	d, err := getDocument(ctx, s.db, id, docID)
	if err != nil {
		return nil, nil, err
	}
	rc, err := s.store.Open(ctx, storage.Private, d.StorageKey)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil, apperror.NotFound("Document file not found")
	}
	return &d, rc, err
}

func (s *Service) DeleteDocument(ctx context.Context, p *middleware.Principal, id, docID string) error {
	v, err := s.manageable(ctx, s.db, p, id, false)
	if err != nil {
		return err
	}
	if v.Status == StatusSuspended && !isAdmin(p) {
		return errSuspendedMedia
	}
	if v.Status == StatusPendingApproval && !isAdmin(p) {
		return apperror.Conflict("Documents cannot be removed while the listing is under review")
	}
	var key string
	err = s.db.QueryRow(ctx, `DELETE FROM vehicle_documents WHERE id = $1 AND vehicle_id = $2 RETURNING storage_key`, docID, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return apperror.NotFound("Document not found")
	}
	if err != nil {
		return err
	}
	if err := s.store.Delete(ctx, storage.Private, key); err != nil {
		slog.WarnContext(ctx, "delete document file failed", "key", key, "error", err)
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// cleanFilename keeps a display-safe base name (no paths or control characters).
func cleanFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' {
			return -1
		}
		return r
	}, name)
	if len([]rune(name)) > 200 {
		name = string([]rune(name)[:200])
	}
	if name == "" || name == "." || name == "/" {
		name = "document"
	}
	return name
}
