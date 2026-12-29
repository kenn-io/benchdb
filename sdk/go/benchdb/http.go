package benchdb

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
)

// NewHTTPClient connects the generated operations to a standard HTTP client.
// Use it instead of NewDefaultClient to upload files: it sends their exact
// bytes, whatever their content type.
func NewHTTPClient(server string, client *http.Client) (*Client, error) {
	api, err := runtime.NewAPIClient(server, runtime.WithHTTPClient(httpDoer{client}))
	if err != nil {
		return nil, err
	}
	return NewClient(rawUploads{api}), nil
}

type httpDoer struct{ client *http.Client }

func (d httpDoer) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return d.client.Do(req.WithContext(ctx))
}

// rawUploads corrects two things the generated runtime does to a raw upload.
// It sends the wildcard media type of the API document as the content type,
// and it encodes a file with a JSON content type as a base64 string.
type rawUploads struct{ runtime.APIClient }

func (c rawUploads) CreateRequest(
	ctx context.Context, params runtime.RequestOptionsParameters, editors ...runtime.RequestEditorFn,
) (*http.Request, error) {
	if params.ContentType != "*/*" {
		return c.APIClient.CreateRequest(ctx, params, editors...)
	}
	params.ContentType = "application/octet-stream"
	file, ok := params.Options.GetBody().(*runtime.File)
	if !ok || file == nil {
		return c.APIClient.CreateRequest(ctx, params, editors...)
	}
	sendFile := func(_ context.Context, req *http.Request) error {
		data, err := file.Bytes()
		if err != nil {
			return err
		}
		req.ContentLength = int64(len(data))
		req.Header.Del("Content-Length")
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
		req.Body, err = req.GetBody()
		return err
	}
	// The caller's editors run last, so they can still replace the body.
	return c.APIClient.CreateRequest(ctx, params, append([]runtime.RequestEditorFn{sendFile}, editors...)...)
}
