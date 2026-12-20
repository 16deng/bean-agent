package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/inputbundle"
)

func (h handler) codingInputs(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	manifest, source, err := h.store.ClaimedCodingInputs(r.Context(), run, r.PathValue("attempt"), true)
	if err != nil {
		return nil, err
	}
	return manifest.Verify(inputbundle.CodingPayload{
		Run: manifest.Run, Attempt: manifest.Attempt,
		Files: []inputbundle.CodingFile{
			{Path: coding.Path, Data: source},
			{Path: inputbundle.CodingSuitePath, Data: coding.Tests},
		},
	})
}

func (h handler) codingInputManifest(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	manifest, _, err := h.store.ClaimedCodingInputs(r.Context(), run, r.PathValue("attempt"), false)
	return manifest, err
}
