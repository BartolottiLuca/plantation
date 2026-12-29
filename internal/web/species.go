package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/catalog"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

type speciesListRow struct {
	ID         uuid.UUID
	Own        bool // the household's, not the shared catalog's
	CommonName string
	Scientific string
	Origin     string
	Retired    bool
	Tasks      int
}

type speciesListData struct {
	page
	Species []speciesListRow
}

type askData struct {
	page
	Name      string
	LabelText string
	Notes     string
	Error     string
	Matches   []domain.Species
	Operator  bool
	NoDrafts  string // why none can start now
	Left      string // what is left of the household's allowance
}

// draftInfo is what the review screen shows above the form so the numbers are
// never mistaken for curated data.
type draftInfo struct {
	IdentifiedAs string
	Confidence   string
	LowConfid    bool
	Alternatives []string
	Reasoning    string
	Model        string
	Retried      bool
	Problems     bool
}

type speciesFormData struct {
	page
	Heading    string
	Action     string
	Submit     string
	Edit       bool
	ReadOnly   bool // a shared species, for anyone but the operator
	Operator   bool
	Form       speciesForm
	Draft      *draftInfo
	Collision  *domain.Species
	Disabled   bool
	Kinds      []domain.TaskKind
	Substrates []domain.SubstrateKind
}

type draftStatusData struct {
	page
	ID       string
	Name     string
	Failed   bool
	Message  string
	Retry    string
	Manual   string
	Existing *domain.Species
	Operator bool
}

// draftingEnabled reports whether a real drafter is wired. A NoopDrafter is the
// disabled feature, so it counts as not enabled.
func (s *Server) draftingEnabled() bool {
	if s.Drafter == nil {
		return false
	}
	_, noop := s.Drafter.(species.NoopDrafter)
	return !noop
}

// addSpecies is the one place that decides whose a new species is (SPEC §17).
func (s *Server) addSpecies(ctx context.Context, a Actor, sp domain.Species) (domain.Species, error) {
	if a.Operator {
		return s.Species.CreateShared(ctx, sp)
	}
	return s.Species.Create(ctx, a.Household.ID, sp)
}

func (a Actor) mayChange(sp domain.Species) bool {
	return sp.HouseholdID != nil || a.Operator
}

var sharedSpecies = &refusal{
	Code: codeForbidden, Message: "This species is shared by every household, so only the operator can change it.",
}

// saveSpecies puts sp where current is kept: the shared catalog or hh's own.
func (s *Server) saveSpecies(ctx context.Context, hh domain.Household, current, sp domain.Species) error {
	if current.HouseholdID == nil {
		return s.Species.UpdateShared(ctx, sp)
	}
	return s.Species.Update(ctx, hh.ID, sp)
}

func (s *Server) speciesList(w http.ResponseWriter, r *http.Request, a Actor) {
	hh := a.Household
	all, err := s.Species.List(r.Context(), hh.ID)
	if err != nil {
		s.internal(w, hh, "listing species", err)
		return
	}
	rows := make([]speciesListRow, 0, len(all))
	for _, sp := range all {
		rows = append(rows, speciesListRow{
			ID:         sp.ID,
			Own:        sp.HouseholdID != nil,
			CommonName: sp.CommonName,
			Scientific: sp.ScientificName,
			Origin:     originLabel(sp.Origin),
			Retired:    sp.Retired,
			Tasks:      len(sp.Tasks),
		})
	}
	sort.Slice(rows, func(i, j int) bool { return strings.ToLower(rows[i].CommonName) < strings.ToLower(rows[j].CommonName) })
	s.render(w, http.StatusOK, "species_list.html", speciesListData{page: s.page(r, hh, "species"), Species: rows})
}

func originLabel(o domain.SpeciesOrigin) string {
	switch o {
	case domain.OriginAI:
		return "Drafted by AI"
	case domain.OriginSeed:
		return "Curated"
	default:
		return "Added by hand"
	}
}

func (s *Server) newSpeciesGET(w http.ResponseWriter, r *http.Request, a Actor) {
	hh := a.Household
	q := r.URL.Query()
	if q.Get("manual") == "1" || !s.draftingEnabled() {
		f := blankSpeciesForm()
		f.CommonName = strings.TrimSpace(q.Get("name"))
		s.renderSpeciesForm(w, r, hh, http.StatusOK, speciesFormData{
			Heading:  "Add a species",
			Action:   "/species/new",
			Submit:   "Add species",
			Form:     f,
			Disabled: !s.draftingEnabled(),
		})
		return
	}
	s.renderAsk(w, r, a, http.StatusOK, askData{Name: strings.TrimSpace(q.Get("name"))})
}

func (s *Server) renderAsk(w http.ResponseWriter, r *http.Request, a Actor, status int, ask askData) {
	hh := a.Household
	left, err := s.draftsLeft(r.Context(), a)
	if err != nil {
		s.internal(w, hh, "reading what is left for drafts", err)
		return
	}
	ask.page, ask.Operator = s.page(r, hh, "add"), a.Operator
	switch {
	case left.blocked():
		ask.NoDrafts, ask.Error = a.whyNoDraft(left), ""
	case left.Allowance != nil:
		ask.Left = fmt.Sprintf("%d of %d drafts left until %s.", left.Left, left.Allowance.Limit,
			left.Allowance.Until.In(hh.Settings.Zone).Format("2 January"))
	}
	s.render(w, status, "species_ask.html", ask)
}

func (s *Server) draftPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	hh := a.Household
	if !s.draftingEnabled() {
		s.redirect(w, r, "/species/new?manual=1")
		return
	}
	req := species.Request{
		Name:      strings.TrimSpace(r.FormValue("name")),
		LabelText: strings.TrimSpace(r.FormValue("label_text")),
		Notes:     strings.TrimSpace(r.FormValue("notes")),
	}
	ask := askData{Name: req.Name, LabelText: req.LabelText, Notes: req.Notes}
	id, matches, err := s.startDraft(r.Context(), a, req, r.FormValue("anyway") == "1")
	if no := asRefusal(err); no != nil {
		ask.Error = no.Message
		s.renderAsk(w, r, a, no.pageStatus(), ask)
		return
	}
	if err != nil {
		s.internal(w, hh, "starting species draft", err)
		return
	}
	if len(matches) > 0 {
		ask.Matches = matches
		s.renderAsk(w, r, a, http.StatusOK, ask)
		return
	}
	s.redirect(w, r, "/drafts/"+id)
}

// startDraft either begins a draft or, unless it is wanted anyway, returns the
// species that the name could already mean and begins none.
func (s *Server) startDraft(ctx context.Context, a Actor, req species.Request, anyway bool) (id string, matches []domain.Species, err error) {
	if err := req.Validate(); err != nil {
		no := &refusal{Code: codeInvalid, Message: capitalise(err.Error()) + "."}
		var wrong *species.RequestError
		if errors.As(err, &wrong) {
			no.Fields = fieldErrors{wrong.Field: no.Message}
		}
		return "", nil, no
	}
	hh := a.Household.ID
	if !anyway {
		all, err := s.Species.List(ctx, hh)
		if err != nil {
			return "", nil, fmt.Errorf("listing species: %w", err)
		}
		if matches = matchSpecies(all, req.Name); len(matches) > 0 {
			return "", matches, nil
		}
	}
	now := s.Clock.Now()
	if !s.draftLimit.Allow(hh, now) {
		return "", nil, &refusal{
			Code: codeRateLimited, Message: "That is a lot of drafts for one hour. Try again a little later, or fill the species in by hand.",
		}
	}
	reserved, err := s.reserveDraft(ctx, a, now)
	if err != nil {
		return "", nil, err
	}
	run := s.draftAndSave(a, req)
	id, err = s.drafts.start(now, hh, req, func(ctx context.Context) draftOutcome {
		out := run(ctx)
		s.settleDraft(a, reserved, out)
		return out
	})
	return id, nil, err
}

// matchSpecies finds the species a typed name could already mean: its slug,
// scientific name or common name, or its genus alone ("monstera"). A name can
// still mean a different plant, so a match is offered to the person and never
// decides for them.
func matchSpecies(all []domain.Species, name string) []domain.Species {
	name = strings.TrimSpace(name)
	key := species.Slugify(name)
	var out []domain.Species
	for _, sp := range all {
		genus, _, _ := strings.Cut(sp.Slug, "-")
		// Slugify keeps only ASCII, so two unrelated names in another script
		// would both come out empty.
		bySlug := key != "" && (key == sp.Slug || key == genus ||
			key == species.Slugify(sp.ScientificName) || key == species.Slugify(sp.CommonName))
		if bySlug || strings.EqualFold(name, strings.TrimSpace(sp.CommonName)) {
			out = append(out, sp)
		}
	}
	return out
}

// saveTimeout bounds the one insert that follows a finished draft.
const saveTimeout = 10 * time.Second

// errSaveFailed marks a draft that was fine but could not be stored, so the
// page does not blame the drafting service for a database problem.
var errSaveFailed = errors.New("saving the drafted species failed")

// draftAndSave is the whole background job: draft, and if the draft is clean and
// the model was reasonably sure of the plant, store it straight away. Anything
// else waits for a person, and an existing species is never overwritten.
func (s *Server) draftAndSave(a Actor, req species.Request) func(context.Context) draftOutcome {
	drafter, hh := s.Drafter, a.Household
	return func(ctx context.Context) draftOutcome {
		res, err := drafter.Draft(ctx, req)
		if err != nil {
			return draftOutcome{State: draftFailed, Result: res, Err: err}
		}
		if len(res.Problems) > 0 {
			return draftOutcome{State: draftNeedsReview, Result: res}
		}

		ctx, cancel := context.WithTimeout(ctx, saveTimeout)
		defer cancel()
		if res.Proposal.Confidence == species.ConfidenceLow {
			out := draftOutcome{State: draftNeedsReview, Result: res}
			// The review page carries the alternatives, so an unsure draft goes there
			// even when its slug is taken, with the existing species pointed out.
			existing, err := s.Species.FindBySlug(ctx, hh.ID, res.Species.Slug)
			switch {
			case err == nil:
				out.Existing = &existing
			case !errors.Is(err, store.ErrNotFound):
				slog.Warn("checking a drafted species against the catalog", "household_id", hh.ID.String(), "slug", res.Species.Slug, "err", err)
			}
			return out
		}
		saved, err := s.addSpecies(ctx, a, res.Species)
		switch {
		case err == nil:
			res.Species = saved
			slog.Info("drafted species saved", "household_id", hh.ID.String(), "slug", res.Species.Slug, "model", res.Model)
			return draftOutcome{State: draftSaved, Result: res}
		case errors.Is(err, store.ErrConflict):
			existing, gerr := s.Species.FindBySlug(ctx, hh.ID, res.Species.Slug)
			if gerr == nil {
				return draftOutcome{State: draftExists, Result: res, Existing: &existing}
			}
			err = gerr
		}
		slog.Error("saving drafted species", "household_id", hh.ID.String(), "slug", res.Species.Slug, "err", err)
		return draftOutcome{State: draftFailed, Result: res, Err: fmt.Errorf("%w: %w", errSaveFailed, err)}
	}
}

func capitalise(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (s *Server) draftGET(w http.ResponseWriter, r *http.Request, a Actor) {
	hh := a.Household
	job, ok := s.drafts.get(hh.ID, r.PathValue("id"))
	if !ok {
		s.notFound(w)
		return
	}
	if job.State != draftPending && isHTMX(r) {
		// The polling fragment is done: send the whole page somewhere better.
		dest := "/drafts/" + job.ID
		if job.State == draftSaved {
			dest = savedDest(job.Result.Species)
		}
		s.redirect(w, r, dest)
		return
	}
	switch job.State {
	case draftPending:
		data := draftStatusData{page: s.page(r, hh, "add"), ID: job.ID, Name: job.Request.Name}
		if isHTMX(r) {
			s.renderPartial(w, http.StatusOK, "species_drafting.html", "draft-pending", data)
			return
		}
		s.render(w, http.StatusOK, "species_drafting.html", data)
	case draftSaved:
		s.redirect(w, r, savedDest(job.Result.Species))
	case draftNeedsReview:
		s.renderReview(w, r, a, job)
	case draftExists:
		s.render(w, http.StatusOK, "species_drafting.html", draftStatusData{
			page:     s.page(r, hh, "add"),
			ID:       job.ID,
			Name:     job.Request.Name,
			Existing: job.Existing,
			Operator: a.Operator,
		})
	default:
		slog.Warn("species draft failed", "household_id", hh.ID.String(), "err", job.Err)
		s.render(w, http.StatusOK, "species_drafting.html", draftStatusData{
			page:    s.page(r, hh, "add"),
			ID:      job.ID,
			Name:    job.Request.Name,
			Failed:  true,
			Message: draftFailureMessage(job.Err),
			Retry:   "/species/new?name=" + queryEscape(job.Request.Name),
			Manual:  "/species/new?manual=1&name=" + queryEscape(job.Request.Name),
		})
	}
}

// savedDest is where a saved draft sends you: straight on to adding the plant,
// with a note that the species was added without review.
func savedDest(sp domain.Species) string {
	return "/plants/new?species=" + sp.ID.String() + "&drafted=1"
}

// draftFailureMessage picks what a person is told. It never quotes the error:
// SDK errors can carry request details that do not belong on a page.
func draftFailureMessage(err error) string {
	switch {
	case errors.Is(err, errSaveFailed):
		return "The species was drafted but could not be saved. Try again in a moment, or fill it in by hand."
	case errors.Is(err, species.ErrRateLimited):
		return "The AI service is rate limiting requests right now. Try again in a minute, or fill the species in by hand."
	case errors.Is(err, species.ErrNoQuota):
		return "The AI account has run out of credit, so drafting is unavailable until it is topped up. Fill the species in by hand."
	case errors.Is(err, species.ErrRefused):
		return "The AI declined to draft this one. Try describing it differently, or fill the species in by hand."
	case errors.Is(err, species.ErrTruncated):
		return "The draft was cut off before it finished. Trying again usually works, or fill the species in by hand."
	case errors.Is(err, species.ErrDisabled):
		return "Drafting is not set up. Fill the species in by hand."
	default:
		return "The drafting service could not be reached. Try again shortly, or fill the species in by hand."
	}
}

func (s *Server) renderReview(w http.ResponseWriter, r *http.Request, a Actor, job draftJob) {
	res := job.Result
	f := speciesFormFromDraft(res)
	info := &draftInfo{
		IdentifiedAs: res.Proposal.IdentifiedAs,
		Confidence:   string(res.Proposal.Confidence),
		LowConfid:    res.Proposal.Confidence == species.ConfidenceLow,
		Alternatives: res.Proposal.Alternatives,
		Reasoning:    res.Proposal.Reasoning,
		Model:        res.Model,
		Retried:      res.Retried,
		Problems:     len(res.Problems) > 0,
	}
	s.renderSpeciesForm(w, r, a.Household, http.StatusOK, speciesFormData{
		Heading:   "Review the drafted species",
		Action:    "/species/new",
		Submit:    "Save species",
		Form:      f,
		Draft:     info,
		Collision: job.Existing,
		Operator:  a.Operator,
	})
}

func (s *Server) createSpeciesPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	hh := a.Household
	f := parseSpeciesForm(r)
	sp, rows := f.build()
	recomputed := f.reconcileIntervals(&sp)
	f.validate(sp, rows)

	data := speciesFormData{Heading: "Add a species", Action: "/species/new", Submit: "Add species", Form: f, Operator: a.Operator}
	if f.Origin == string(domain.OriginAI) {
		data.Heading, data.Submit = "Review the drafted species", "Save species"
	}
	if !f.ok() {
		data.Form = f
		s.renderSpeciesForm(w, r, hh, http.StatusBadRequest, data)
		return
	}
	if recomputed {
		data.Form = f
		s.renderSpeciesForm(w, r, hh, http.StatusOK, data)
		return
	}

	sp.Origin, sp.AIModel, sp.AIDraftedAt = f.provenance()
	saved, err := s.addSpecies(r.Context(), a, sp)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			existing, gerr := s.Species.FindBySlug(r.Context(), hh.ID, sp.Slug)
			if gerr == nil {
				f.Errors["slug"] = "A species with this slug already exists."
				data.Form, data.Collision = f, &existing
				s.renderSpeciesForm(w, r, hh, http.StatusConflict, data)
				return
			}
		}
		s.internal(w, hh, "creating species", err)
		return
	}
	s.redirect(w, r, "/plants/new?species="+saved.ID.String())
}

func (s *Server) editSpeciesGET(w http.ResponseWriter, r *http.Request, a Actor) {
	sp, ok := s.pathSpecies(w, r, a.Household)
	if !ok {
		return
	}
	d := editData(sp, speciesFormFrom(sp, true))
	if !a.mayChange(sp) {
		d.Heading, d.ReadOnly = sp.CommonName, true
		d.Form.Tasks = d.Form.Tasks[:len(sp.Tasks)]
	}
	s.renderSpeciesForm(w, r, a.Household, http.StatusOK, d)
}

func (s *Server) pathSpecies(w http.ResponseWriter, r *http.Request, hh domain.Household) (domain.Species, bool) {
	id, ok := parseID(w, r)
	if !ok {
		return domain.Species{}, false
	}
	sp, err := s.Species.Get(r.Context(), hh.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return domain.Species{}, false
		}
		s.internal(w, hh, "loading species", err)
		return domain.Species{}, false
	}
	return sp, true
}

func editData(sp domain.Species, f speciesForm) speciesFormData {
	return speciesFormData{
		Heading: "Edit " + sp.CommonName,
		Action:  "/species/" + sp.ID.String() + "/edit",
		Submit:  "Save",
		Edit:    true,
		Form:    f,
	}
}

func (s *Server) editSpeciesPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	hh := a.Household
	current, ok := s.pathSpecies(w, r, hh)
	if !ok {
		return
	}
	if !a.mayChange(current) {
		http.Error(w, sharedSpecies.Message, sharedSpecies.pageStatus())
		return
	}
	f := parseSpeciesForm(r)
	f.Slug = current.Slug // identity comes from the path, never the form
	sp, rows := f.build()
	sp.ID = current.ID
	recomputed := f.reconcileIntervals(&sp)
	f.validate(sp, rows)

	data := editData(current, f)
	if !f.ok() {
		s.renderSpeciesForm(w, r, hh, http.StatusBadRequest, data)
		return
	}
	if recomputed {
		s.renderSpeciesForm(w, r, hh, http.StatusOK, data)
		return
	}
	if err := s.saveSpecies(r.Context(), hh, current, sp); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return
		}
		s.internal(w, hh, "updating species", err)
		return
	}
	s.redirect(w, r, "/species")
}

func (s *Server) renderSpeciesForm(w http.ResponseWriter, r *http.Request, hh domain.Household, status int, d speciesFormData) {
	nav := "add"
	if d.Edit {
		nav = "species"
	}
	d.page = s.page(r, hh, nav)
	d.Kinds = catalog.SpeciesTaskKinds()
	d.Substrates = []domain.SubstrateKind{domain.Peat, domain.Cactus, domain.Coir}
	if d.Form.Errors == nil {
		d.Form.Errors = map[string]string{}
	}
	s.render(w, status, "species_form.html", d)
}

func queryEscape(s string) string { return url.QueryEscape(s) }
