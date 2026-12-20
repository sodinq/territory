package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"slices"
	"strings"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"go.uber.org/zap"
)

const maxManifestBytes = 64 << 10

func (s *Server) handleExtensionPackage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := v1.ValidateName(name); err != nil {
		writeError(w, ErrInvalid(fmt.Sprintf("extension name: %v", err)))
		return
	}
	store := s.opts.Extensions
	if store == nil {
		writeError(w, newError(http.StatusNotFound, reasonNotFound,
			"extension package installs are disabled: this control plane has no extension directory configured", nil))
		return
	}
	existing, err := s.opts.Resources.Get(r.Context(), v1.KindExtension, name)
	verb := VerbCreate
	switch {
	case err == nil:
		verb = VerbUpdate
	case !errors.Is(err, storage.ErrNotFound):
		writeError(w, err)
		return
	}
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: verb, Kind: v1.KindExtension, Name: name}) {
		return
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		writeError(w, ErrInvalid("extension packages are uploaded as multipart/form-data: a manifest part, then one part per file"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, extension.MaxPackageBytes+(1<<20))
	reader := multipart.NewReader(r.Body, params["boundary"])
	var (
		manifestSrc []byte
		manifest    *extension.Manifest
		staging     *extension.Staging
		signature   string
	)
	defer func() {
		if staging != nil {
			staging.Abort()
		}
	}()
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, ErrInvalid("read package upload: "+err.Error()))
			return
		}
		switch {
		case part.FormName() == "manifest":
			data, err := io.ReadAll(io.LimitReader(part, maxManifestBytes+1))
			if err != nil {
				writeError(w, ErrInvalid("read manifest: "+err.Error()))
				return
			}
			if len(data) > maxManifestBytes {
				writeError(w, ErrInvalid(fmt.Sprintf("manifest is larger than %d bytes", maxManifestBytes)))
				return
			}
			manifestSrc = data
			manifest, err = extension.DecodeString(extension.ManifestFileName, data)
			if err != nil {
				writeError(w, ErrInvalid(err.Error()))
				return
			}
			if manifest.ID != name {
				writeError(w, ErrInvalid(fmt.Sprintf("manifest declares extension %q but the request installs %q", manifest.ID, name)))
				return
			}
			staging, err = store.Begin(manifest.ID, manifest.Version)
			if err != nil {
				writeError(w, packageError(err))
				return
			}
		case part.FormName() == "signature":
			data, err := io.ReadAll(io.LimitReader(part, 4096))
			if err != nil {
				writeError(w, ErrInvalid("read signature: "+err.Error()))
				return
			}
			signature = strings.TrimSpace(string(data))
			if len(signature) > 1024 {
				writeError(w, ErrInvalid("signature is too long"))
				return
			}
		case part.FileName() != "":
			if staging == nil {
				writeError(w, ErrInvalid("send the manifest part before the file parts"))
				return
			}
			fileName := part.Header.Get("X-Territory-Path")
			if fileName == "" {
				fileName = part.FileName()
			}
			if err := staging.WriteFile(fileName, part, 0o644); err != nil {
				writeError(w, packageError(err))
				return
			}
		default:
			writeError(w, ErrInvalid(fmt.Sprintf("unexpected form field %q; a package is a manifest part plus one part per file", part.FormName())))
			return
		}
		_ = part.Close()
	}
	if manifest == nil || staging == nil {
		writeError(w, ErrInvalid("the upload has no manifest part"))
		return
	}
	digest, err := staging.Digest(manifestSrc)
	if err != nil {
		writeError(w, packageError(err))
		return
	}
	_, signerKey, err := extension.CheckPackage(s.opts.ExtensionVerification, digest, signature)
	if err != nil {
		writeError(w, ErrInvalid(err.Error()))
		return
	}
	installed, err := staging.CommitSigned(manifestSrc, manifest.Entrypoint, signature)
	if err != nil {
		writeError(w, packageError(err))
		return
	}
	staging = nil
	object, err := s.recordInstalledExtension(r.Context(), existing, manifest, installed, signerKey)
	if err != nil {
		writeError(w, err)
		return
	}
	code := http.StatusCreated
	if existing != nil {
		code = http.StatusOK
	}
	writeJSON(w, code, object)
}

func (s *Server) handleExtensionPackageDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := v1.ValidateName(name); err != nil {
		writeError(w, ErrInvalid(fmt.Sprintf("extension name: %v", err)))
		return
	}
	store := s.opts.Extensions
	if store == nil {
		writeError(w, newError(http.StatusNotFound, reasonNotFound,
			"extension downloads are disabled: this control plane has no extension directory configured", nil))
		return
	}
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbGet, Kind: v1.KindExtension, Name: name, Subresource: "package"}) {
		return
	}
	version := r.URL.Query().Get("version")
	snap, err := s.opts.Resources.Get(r.Context(), v1.KindExtension, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, newError(http.StatusNotFound, reasonNotFound, fmt.Sprintf("extension %q is not installed", name), nil))
			return
		}
		writeError(w, err)
		return
	}
	if version == "" {
		extensionObject, ok := snap.Object.(*v1.Extension)
		if !ok {
			writeError(w, newError(http.StatusInternalServerError, reasonInternal, "extension object has an unexpected type", nil))
			return
		}
		version = extensionObject.Spec.Version
	}
	pkg, err := store.Read(name, version)
	if err != nil {
		switch {
		case errors.Is(err, extension.ErrNotInstalled):
			writeError(w, newError(http.StatusNotFound, reasonNotFound, fmt.Sprintf("extension %q version %q is not installed on this control plane", name, version), nil))
		case errors.Is(err, extension.ErrInvalid):
			writeError(w, ErrInvalid(err.Error()))
		default:
			writeError(w, err)
		}
		return
	}
	writer := multipart.NewWriter(w)
	w.Header().Set("Content-Type", writer.FormDataContentType())
	w.WriteHeader(http.StatusOK)
	if err := writer.WriteField("manifest", string(pkg.Manifest)); err != nil {
		s.log.Warn("stream extension package manifest", zap.String("extension", name), zap.Error(err))
		return
	}
	if pkg.Signature != "" {
		if err := writer.WriteField("signature", pkg.Signature); err != nil {
			return
		}
	}
	for _, file := range pkg.Files {
		header := make(textproto.MIMEHeader)
		disposition := mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": path.Base(file.Name)})
		header.Set("Content-Disposition", disposition)
		header.Set("Content-Type", "application/octet-stream")
		header.Set("X-Territory-Path", file.Name)
		part, err := writer.CreatePart(header)
		if err != nil {
			return
		}
		if _, err := part.Write(file.Data); err != nil {
			return
		}
	}
	_ = writer.Close()
}

func packageError(err error) error {
	switch {
	case errors.Is(err, extension.ErrInvalid):
		return ErrInvalid(err.Error())
	case errors.Is(err, extension.ErrVersionExists):
		return newError(http.StatusConflict, reasonAlreadyExists, err.Error(), nil)
	default:
		return err
	}
}

func (s *Server) recordInstalledExtension(ctx context.Context, existing *resource.Snapshot, manifest *extension.Manifest, installed extension.Installed, signerKey string) (*v1.Extension, error) {
	manifestAPI := manifest.ToAPI()
	object := &v1.Extension{
		TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindExtension},
		Spec: v1.ExtensionSpec{
			Version:        manifest.Version,
			Platform:       manifestAPI.Platform,
			Capabilities:   slices.Clone(manifest.Capabilities),
			Manifest:       manifestAPI,
			ExecutablePath: installed.Entrypoint,
			Checksum:       installed.Checksum,
			Signed:         installed.Signature != "",
			SignerKey:      signerKey,
		},
	}
	object.ObjectMeta.Name = manifest.ID
	var err error
	if existing == nil {
		var snap *resource.Snapshot
		snap, err = s.opts.Resources.Create(ctx, object)
		if err != nil {
			return nil, err
		}
		object = snap.Object.(*v1.Extension)
	} else {
		object.ObjectMeta.ResourceVersion = existing.Revision
		var snap *resource.Snapshot
		snap, err = s.opts.Resources.Update(ctx, object, existing.Revision)
		if err != nil {
			return nil, err
		}
		object = snap.Object.(*v1.Extension)
	}
	generation := object.ObjectMeta.Generation
	object.Status = v1.ExtensionStatus{
		Phase:              v1.ExtensionPhaseInstalled,
		ObservedGeneration: generation,
		Conditions: []v1.Condition{{
			Type:               v1.ConditionReady,
			Status:             v1.ConditionTrue,
			Reason:             "Installed",
			Message:            fmt.Sprintf("package %s installed", manifest.Version),
			ObservedGeneration: generation,
		}},
	}
	if _, err := s.opts.Resources.UpdateStatus(ctx, object, resource.AnyStatusRevision); err != nil {
		return nil, fmt.Errorf("record extension status: %w", err)
	}
	return object, nil
}

func (s *Server) refuseExtensionDelete(ctx context.Context, name string) error {
	var users []string
	workloads, err := s.opts.Resources.List(ctx, v1.KindWorkload, resource.ListOptions{})
	if err != nil {
		return err
	}
	for _, snap := range workloads {
		workload, ok := snap.Object.(*v1.Workload)
		if !ok {
			continue
		}
		_, required := workload.Spec.Extensions[name]
		providesContent := slices.ContainsFunc(workload.Spec.Content, func(requirement v1.ContentRequirement) bool {
			return requirement.Provider == name
		})
		if workload.Spec.Runtime == name || required || providesContent {
			users = append(users, "workload "+workload.ObjectMeta.Name)
		}
	}
	definitions, err := s.opts.Resources.List(ctx, v1.KindResourceDefinition, resource.ListOptions{})
	if err != nil {
		return err
	}
	for _, snap := range definitions {
		definition, ok := snap.Object.(*v1.ResourceDefinition)
		if !ok || definition.DeletionTimestamp != nil {
			continue
		}
		if definition.Spec.OwnerExtension == name {
			users = append(users, "resourcedefinition "+definition.ObjectMeta.Name)
		}
	}
	if len(users) == 0 {
		return nil
	}
	slices.Sort(users)
	pronoun := "it"
	if len(users) > 1 {
		pronoun = "them"
	}
	return newError(http.StatusConflict, reasonConflict,
		fmt.Sprintf("cannot delete extension %q: in use by %s; remove %s first", name, strings.Join(users, ", "), pronoun), nil)
}
