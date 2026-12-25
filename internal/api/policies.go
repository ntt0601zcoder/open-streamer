package api

import (
	"bytes"
	"cmp"
	"errors"
	"net/http"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The policy routes (the API contract's C).
const (
	pathPolicies     = "/api/v1/policies"
	pathPolicy       = "/api/v1/policies/{code}"
	pathPolicyStatus = "/api/v1/policies/{code}/status"
)

// msgNoPolicy is the answer for a code no policy in force has, or none
// can have.
const msgNoPolicy = "no such policy"

// PolicyInUseError is DeletePolicy's error while a configured stream or a
// template names the policy in its raw document; Streams and Templates are
// their names. It is answered 409 policy_in_use.
type PolicyInUseError struct {
	Streams   []string
	Templates []string
}

// Error says how many streams and templates name the policy; the names
// are in Streams and Templates.
func (e *PolicyInUseError) Error() string {
	return "api: the policy is in use by " + count(len(e.Streams), "stream") + " and " + count(len(e.Templates), "template")
}

// names is the 409's errors: "stream <name>" for each stream and
// "template <name>" for each template, sorted. A fresh slice.
func (e *PolicyInUseError) names() []string {
	out := make([]string, 0, len(e.Streams)+len(e.Templates))
	for _, n := range e.Streams {
		out = append(out, "stream "+n)
	}
	for _, n := range e.Templates {
		out = append(out, "template "+n)
	}
	slices.Sort(out)
	return out
}

// policyList is the document of GET /api/v1/policies.
type policyList struct {
	Policies []spec.Policy `json:"policies"` // by code, redacted; [] when none
}

// PolicyStatus is the document of GET /api/v1/policies/{code}/status: who
// uses a policy in force, and what it refused.
type PolicyStatus struct {
	Code string `json:"code"`
	// Streams are the configured and the runtime streams whose resolved
	// spec names the policy, sorted; [] when none.
	Streams []string `json:"streams"`
	// Templates are the templates that name it, sorted; [] when none.
	Templates []string `json:"templates"`
	// Refused is the play requests the policy refused by reason, every
	// reason present, counted since the server started or the code was
	// created. A session the sweep ends is not among them.
	Refused map[string]uint64 `json:"refused"`
}

// putPolicyResult is the answer to a policy PUT.
type putPolicyResult struct {
	Policy  spec.Policy `json:"policy"`
	Applied string      `json:"applied"` // created, updated or unchanged
}

// policyCode returns the path's policy code; a code no policy can have is
// answered 404, and the Backend is not asked.
func policyCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	code := r.PathValue("code")
	if !spec.ValidPolicyCode(code) {
		writeError(w, http.StatusNotFound, codeNotFound, msgNoPolicy, nil)
		return "", false
	}
	return code, true
}

// listPolicies serves every policy in force, by code, each redacted: the
// token secret is write-only for every role.
func (a *API) listPolicies(w http.ResponseWriter, _ *http.Request) {
	list := a.opt.Backend.Policies()
	out := policyList{Policies: make([]spec.Policy, len(list))}
	for i, p := range list {
		out.Policies[i] = p.Redacted()
	}
	slices.SortFunc(out.Policies, func(x, y spec.Policy) int { return cmp.Compare(x.Code, y.Code) })
	writeJSON(w, http.StatusOK, out)
}

// getPolicy serves one policy, redacted, with the ETag of the raw policy:
// a keyed tag, so it tells nothing of the secret, and a change of the
// secret changes it.
func (a *API) getPolicy(w http.ResponseWriter, r *http.Request) {
	code, ok := policyCode(w, r)
	if !ok {
		return
	}
	p, ok := a.opt.Backend.Policy(code)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, msgNoPolicy, nil)
		return
	}
	w.Header().Set("ETag", p.ETag())
	writeJSON(w, http.StatusOK, p.Redacted())
}

// putPolicy creates or replaces one policy. The body is bounded by
// spec.MaxPolicyBody; the policy's own rules, its encoded size included,
// and those across sections are the apply's (422).
func (a *API) putPolicy(w http.ResponseWriter, r *http.Request) {
	code, ok := policyCode(w, r)
	if !ok {
		return
	}
	if !isMedia(r, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, codeMediaType, "the body must be application/json", nil)
		return
	}
	if r.ContentLength > spec.MaxPolicyBody {
		tooLarge(w, spec.MaxPolicyBody)
		return
	}
	// One byte more than DecodePolicy accepts, so a longer body is found
	// too long here and not cut into a document that happens to parse.
	body := http.MaxBytesReader(w, r.Body, spec.MaxPolicyBody+1)
	raw, err := readAll(body, spec.MaxPolicyBody)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			tooLarge(w, spec.MaxPolicyBody)
			return
		}
		writeError(w, http.StatusBadRequest, codeBadRequest, "the body could not be read", nil)
		return
	}
	p, err := spec.DecodePolicy(bytes.NewReader(raw))
	if err != nil {
		// encoding/json's errors name fields and types and quote no
		// string value.
		writeError(w, http.StatusBadRequest, codeBadRequest, err.Error(), nil)
		return
	}
	switch p.Code {
	case "":
		p.Code = code
	case code:
	default:
		writeError(w, http.StatusBadRequest, codeBadRequest, "the body's code is not the path's", nil)
		return
	}
	// A document that came back from a redacted response holds the mask
	// for the token secret: the Backend keeps the stored one, or refuses
	// it with config.Errors.
	applied, stored, err := a.opt.Backend.PutPolicy(r.Context(), p, r.Header.Get("If-Match"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if applied == "created" {
		status = http.StatusCreated
	}
	w.Header().Set("ETag", stored.ETag())
	writeJSON(w, status, putPolicyResult{Policy: stored.Redacted(), Applied: applied})
}

// deletePolicy removes one policy; one that a stream or a template names
// is refused (PolicyInUseError).
func (a *API) deletePolicy(w http.ResponseWriter, r *http.Request) {
	code, ok := policyCode(w, r)
	if !ok {
		return
	}
	if err := a.opt.Backend.DeletePolicy(r.Context(), code, r.Header.Get("If-Match")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// policyStatus serves who uses a policy in force and what it refused.
func (a *API) policyStatus(w http.ResponseWriter, r *http.Request) {
	code, ok := policyCode(w, r)
	if !ok {
		return
	}
	st, ok := a.opt.Backend.PolicyStatus(code)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, msgNoPolicy, nil)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
