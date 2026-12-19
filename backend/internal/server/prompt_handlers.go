// Negotiates JSON and multipart prompts, and streams uploaded images into agent payloads.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"

	"github.com/maruel/apisdkgen/apidto"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/server/api"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	logv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

const promptFormMediaType = "multipart/form-data"

func handlePrompt[In any, PtrIn interface {
	*In
	validatable
}, Out any](fn func(context.Context, PtrIn, []logv4.ImageData) (*Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, images, ok := readPromptRequest[In, PtrIn](w, r)
		if !ok {
			return
		}
		out, err := fn(r.Context(), in, images)
		writeJSONResponse(r.Context(), w, out, err)
	}
}

func handleTaskPrompt[In any, PtrIn interface {
	*In
	validatable
}, Out any](resolver taskEntryResolver, fn func(context.Context, *taskmgr.Entry, PtrIn, []logv4.ImageData) (*Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		entry, err := resolver.getTask(r)
		if err != nil {
			writeError(r.Context(), w, err)
			return
		}
		in, images, ok := readPromptRequest[In, PtrIn](w, r)
		if !ok {
			return
		}
		out, err := fn(r.Context(), entry, in, images)
		writeJSONResponse(r.Context(), w, out, err)
	}
}

func readPromptRequest[In any, PtrIn interface {
	*In
	validatable
}](w http.ResponseWriter, r *http.Request) (PtrIn, []logv4.ImageData, bool) {
	in := PtrIn(new(In))
	if !negotiateContent(w, r, []string{apidto.MediaTypeJSON, promptFormMediaType}, apidto.MediaTypeJSON) {
		return in, nil, false
	}
	var images []logv4.ImageData
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType == promptFormMediaType && err == nil {
		images, err = readPromptMultipart(r, params["boundary"], in)
		if err != nil {
			if _, ok := errors.AsType[*api.Error](err); !ok {
				err = promptError("failed to read request body", err)
			}
			writeError(r.Context(), w, err)
			return in, nil, false
		}
	} else if !readAndDecodeBody(w, r, in) {
		return in, nil, false
	}
	populatePathParams(r, in)
	if err := in.Validate(); err != nil {
		writeError(r.Context(), w, err)
		return in, nil, false
	}
	return in, images, true
}

// readPromptMultipart streams binary parts into the agent's base64 representation.
// A rejected part is an *api.Error; a transport failure is not.
func readPromptMultipart(r *http.Request, boundary string, input any) (_ []logv4.ImageData, retErr error) {
	source := requestBodyReader{ctx: r.Context(), r: r.Body}
	defer func() { retErr = errors.Join(retErr, source.err, r.Body.Close()) }()
	reader := multipart.NewReader(&source, boundary)
	part, err := reader.NextPart()
	if err != nil {
		return nil, promptError("failed to read prompt metadata", err)
	}
	if part.FormName() != "request" || part.FileName() != "" {
		return nil, promptError("first multipart part must be request JSON", nil)
	}
	decodeErr := json.UnmarshalDecode(jsontext.NewDecoder(part), input, json.RejectUnknownMembers(true))
	_, drainErr := io.Copy(io.Discard, part)
	if err := errors.Join(decodeErr, drainErr); err != nil {
		return nil, promptError("invalid prompt metadata", err)
	}
	var images []logv4.ImageData
	for {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			// Surface late transport errors after the closing multipart boundary.
			_, err = io.Copy(io.Discard, &source)
			if err != nil {
				return nil, err
			}
			return images, r.Context().Err()
		}
		if err != nil {
			return nil, promptError("failed to read prompt image", err)
		}
		if part.FormName() != "image-"+strconv.Itoa(len(images)) {
			return nil, promptError("multipart images must be named image-N in order", nil)
		}
		mediaType := part.Header.Get("Content-Type")
		if !slices.Contains(v2.ImageUploadConstraints().AllowedMediaTypes, mediaType) {
			return nil, promptError("unsupported image type", nil)
		}
		source := bufio.NewReader(part)
		prefix, err := source.Peek(512)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, promptError("failed to read image content", err)
		}
		if len(prefix) == 0 || http.DetectContentType(prefix) != mediaType {
			return nil, promptError("image content does not match its media type", nil)
		}
		var encoded bytes.Buffer
		encoder := base64.NewEncoder(base64.StdEncoding, &encoded)
		_, err = io.Copy(encoder, source)
		if err := errors.Join(err, encoder.Close()); err != nil {
			return nil, promptError("failed to read image payload", err)
		}
		images = append(images, logv4.ImageData{MediaType: mediaType, Data: encoded.String()})
	}
}

// promptError reports a rejected prompt request with the server-only cause.
func promptError(msg string, cause error) *api.Error {
	return &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: msg, Cause: cause}
}

func promptToAgent(p v2.Prompt, images []logv4.ImageData) (agent.Prompt, error) {
	if len(p.Images) != len(images) {
		return agent.Prompt{}, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "prompt images must reference matching multipart files"}
	}
	for i := range p.Images {
		if p.Images[i].URL != "cid:image-"+strconv.Itoa(i) {
			return agent.Prompt{}, &api.Error{Status: http.StatusBadRequest, Code: api.CodeBadRequest, Message: "image URL must reference its multipart image-N part"}
		}
	}
	return agent.Prompt{Text: p.Text, Images: images}, nil
}
