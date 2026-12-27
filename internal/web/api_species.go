package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

// speciesFacts is what a species record says, but for how often to water: that
// can be left to us on the way in, and never is on the way out.
type speciesFacts struct {
	CommonName     string               `json:"common_name"`
	ScientificName string               `json:"scientific_name"`
	Description    string               `json:"description"`
	CareAdvice     string               `json:"care_advice"`
	Substrate      domain.SubstrateKind `json:"substrate"`
	Kc             float64              `json:"kc" doc:"The crop coefficient, from 0.1 to 1.5."`
	MAD            float64              `json:"mad" doc:"How much of the soil's water may go before it needs more, from 0.2 to 0.9."`
	DormantMonths  []time.Month         `json:"dormant_months" doc:"1 to 12. Indoors only."`
	DormancyFactor float64              `json:"dormancy_factor" doc:"What kc is multiplied by in those months."`
	MinTempC       float64              `json:"min_temp_c"`
	FrostTender    bool                 `json:"frost_tender"`
	Tasks          []apiSpeciesTask     `json:"tasks" doc:"Watering is not among them: every plant has it."`
}

type apiSpeciesTask struct {
	Slug         string           `json:"slug" doc:"Unique within the species, and its identity for good: renaming one orphans what was logged under it."`
	Kind         domain.TaskKind  `json:"kind" doc:"Not water, and not inspect."`
	Label        string           `json:"label"`
	IntervalDays int              `json:"interval_days"`
	ActiveMonths []time.Month     `json:"active_months" doc:"1 to 12. Empty means all year."`
	OnlyIn       *domain.Location `json:"only_in" doc:"Null when it applies wherever the plant is."`
}

func factsOf(sp domain.Species) speciesFacts {
	out := speciesFacts{
		CommonName: sp.CommonName, ScientificName: sp.ScientificName, Description: sp.Description, CareAdvice: sp.CareAdvice,
		Substrate: sp.Substrate, Kc: sp.Kc, MAD: sp.MAD, DormantMonths: sp.DormantMonths, DormancyFactor: sp.DormancyFactor,
		MinTempC: sp.MinTempC, FrostTender: sp.FrostTender,
	}
	for _, t := range sp.Tasks {
		task := apiSpeciesTask{Slug: t.Slug, Kind: t.Kind, Label: t.Label, IntervalDays: t.IntervalDays, ActiveMonths: t.ActiveMonths}
		if t.OnlyIn != "" {
			task.OnlyIn = &t.OnlyIn
		}
		out.Tasks = append(out.Tasks, task)
	}
	return out
}

func (f speciesFacts) species() domain.Species {
	sp := domain.Species{
		CommonName: strings.TrimSpace(f.CommonName), ScientificName: strings.TrimSpace(f.ScientificName),
		Description: strings.TrimSpace(f.Description), CareAdvice: strings.TrimSpace(f.CareAdvice),
		Substrate: f.Substrate, Kc: f.Kc, MAD: f.MAD, DormantMonths: f.DormantMonths, DormancyFactor: f.DormancyFactor,
		MinTempC: f.MinTempC, FrostTender: f.FrostTender,
	}
	for _, t := range f.Tasks {
		task := domain.SpeciesTask{Slug: t.Slug, Kind: t.Kind, Label: strings.TrimSpace(t.Label), IntervalDays: t.IntervalDays, ActiveMonths: t.ActiveMonths}
		if t.OnlyIn != nil {
			task.OnlyIn = *t.OnlyIn
		}
		sp.Tasks = append(sp.Tasks, task)
	}
	return sp
}

type speciesInput struct {
	speciesFacts
	BaseIntervalDays *int `json:"base_interval_days" doc:"Null, with the other two, to have all three worked out from kc, mad and substrate."`
	MinIntervalDays  *int `json:"min_interval_days"`
	MaxIntervalDays  *int `json:"max_interval_days"`
	Retired          bool `json:"retired" doc:"Not offered for a new plant."`
}

// check returns the species that in describes. slug is its identity already, or
// "" to take it from the scientific name.
func (in speciesInput) check(slug string) (domain.Species, error) {
	sp := in.species()
	sp.Slug, sp.Retired = slug, in.Retired
	if sp.Slug == "" {
		sp.Slug = species.Slugify(sp.ScientificName)
	}
	early := fieldErrors{}
	given := map[string]*int{
		"base_interval_days": in.BaseIntervalDays, "min_interval_days": in.MinIntervalDays, "max_interval_days": in.MaxIntervalDays,
	}
	if in.BaseIntervalDays == nil && in.MinIntervalDays == nil && in.MaxIntervalDays == nil {
		// When it cannot be worked out, kc, mad or substrate is refused below, and
		// that is the whole of what is wrong.
		base, lo, hi, ok := modelledIntervals(sp)
		sp.BaseIntervalDays, sp.MinIntervalDays, sp.MaxIntervalDays = base, lo, hi
		if ok {
			given = nil
		}
	} else {
		for field, days := range given {
			if days == nil {
				early.set(field, "Give all three intervals, or none")
			}
		}
		if len(early) == 0 {
			sp.BaseIntervalDays, sp.MinIntervalDays, sp.MaxIntervalDays = *in.BaseIntervalDays, *in.MinIntervalDays, *in.MaxIntervalDays
			given = nil
		}
	}
	found := checkSpecies(sp)
	for field := range given {
		delete(found, field)
	}
	early.merge(found)
	return sp, early.refusal()
}

type apiSpecies struct {
	ID   uuid.UUID `json:"id"`
	Slug string    `json:"slug"`
	speciesFacts
	BaseIntervalDays int                  `json:"base_interval_days"`
	MinIntervalDays  int                  `json:"min_interval_days"`
	MaxIntervalDays  int                  `json:"max_interval_days"`
	Retired          bool                 `json:"retired"`
	Shared           bool                 `json:"shared" doc:"In every household's catalog, not only yours."`
	MayChange        bool                 `json:"may_change" doc:"Whether whoever asks may change it."`
	Origin           domain.SpeciesOrigin `json:"origin" doc:"Who chose its numbers."`
	AIModel          *string              `json:"ai_model"`
	AIDraftedAt      *time.Time           `json:"ai_drafted_at"`
}

func (a Actor) apiSpecies(sp domain.Species) apiSpecies {
	return apiSpecies{
		ID: sp.ID, Slug: sp.Slug, speciesFacts: factsOf(sp), BaseIntervalDays: sp.BaseIntervalDays,
		MinIntervalDays: sp.MinIntervalDays, MaxIntervalDays: sp.MaxIntervalDays, Retired: sp.Retired,
		Shared: sp.HouseholdID == nil, MayChange: a.mayChange(sp),
		Origin: sp.Origin, AIModel: orNull(sp.AIModel), AIDraftedAt: sp.AIDraftedAt,
	}
}

func (s *Server) apiSpeciesList(c *apiCall, _ nothing) (apiList[apiSpecies], error) {
	var out apiList[apiSpecies]
	all, err := s.Species.List(c.Context(), c.Household.ID)
	if err != nil {
		return out, fmt.Errorf("listing species: %w", err)
	}
	for _, sp := range all {
		out.Items = append(out.Items, c.apiSpecies(sp))
	}
	slices.SortStableFunc(out.Items, func(a, b apiSpecies) int {
		return cmp.Compare(strings.ToLower(a.CommonName), strings.ToLower(b.CommonName))
	})
	return out, nil
}

func (s *Server) apiOneSpecies(c *apiCall, _ nothing) (apiSpecies, error) {
	id, err := c.uuid("id")
	if err != nil {
		return apiSpecies{}, err
	}
	sp, err := s.Species.Get(c.Context(), c.Household.ID, id)
	if err != nil {
		return apiSpecies{}, err
	}
	return c.apiSpecies(sp), nil
}

type newSpecies struct {
	speciesInput
	Slug    *string `json:"slug" doc:"Null to make it from the scientific name."`
	DraftID *string `json:"draft_id" doc:"The draft this was reviewed from, so that the record says a model chose its numbers."`
}

func (s *Server) apiAddSpecies(c *apiCall, in newSpecies) (apiSpecies, error) {
	slug := ""
	if in.Slug != nil {
		slug = strings.TrimSpace(*in.Slug)
	}
	sp, err := in.check(slug)
	if err != nil {
		return apiSpecies{}, err
	}
	sp.Origin = domain.OriginManual
	if in.DraftID != nil {
		if job, ok := s.drafts.get(c.Household.ID, *in.DraftID); ok && job.State == draftNeedsReview {
			from := job.Result.Species
			sp.Origin, sp.AIModel, sp.AIDraftedAt = from.Origin, from.AIModel, from.AIDraftedAt
		}
	}
	saved, err := s.addSpecies(c.Context(), c.Actor, sp)
	if errors.Is(err, store.ErrConflict) {
		const taken = "A species with this slug already exists."
		return apiSpecies{}, &refusal{Code: codeConflict, Message: taken, Fields: fieldErrors{"slug": taken}}
	}
	if err != nil {
		return apiSpecies{}, fmt.Errorf("creating species: %w", err)
	}
	return c.apiSpecies(saved), nil
}

func (s *Server) apiChangeSpecies(c *apiCall, in speciesInput) (apiSpecies, error) {
	id, err := c.uuid("id")
	if err != nil {
		return apiSpecies{}, err
	}
	current, err := s.Species.Get(c.Context(), c.Household.ID, id)
	if err != nil {
		return apiSpecies{}, err
	}
	if !c.mayChange(current) {
		return apiSpecies{}, sharedSpecies
	}
	sp, err := in.check(current.Slug)
	if err != nil {
		return apiSpecies{}, err
	}
	sp.ID = current.ID
	if err := s.saveSpecies(c.Context(), c.Household, current, sp); err != nil {
		return apiSpecies{}, fmt.Errorf("updating species: %w", err)
	}
	if sp, err = s.Species.Get(c.Context(), c.Household.ID, id); err != nil {
		return apiSpecies{}, err
	}
	return c.apiSpecies(sp), nil
}

type newDraft struct {
	Name      string  `json:"name" doc:"A common or scientific name."`
	LabelText *string `json:"label_text" doc:"Anything printed on its label."`
	Notes     *string `json:"notes"`
	Anyway    *bool   `json:"anyway" doc:"Draft it even if the name could mean a species that is here already."`
}

// apiDraftState is draftState for the outside, and one more: no draft was begun.
type apiDraftState string

const (
	stateMatched     apiDraftState = "matched"
	statePending     apiDraftState = "pending"
	stateSaved       apiDraftState = "saved"
	stateNeedsReview apiDraftState = "needs_review"
	stateExists      apiDraftState = "exists"
	stateFailed      apiDraftState = "failed"
)

type apiDraft struct {
	ID       *string       `json:"id" doc:"Null when state is matched. A draft is kept for half an hour."`
	State    apiDraftState `json:"state" doc:"matched: the name could mean one of matches, and nothing was begun. pending: ask again shortly. saved: it is species. needs_review: proposal was not saved, and waits for a person to post it as a species with draft_id. exists: species already had its slug, and nothing was changed. failed: message says why."`
	Matches  []apiSpecies  `json:"matches"`
	Species  *apiSpecies   `json:"species"`
	Proposal *apiProposal  `json:"proposal"`
	Message  *string       `json:"message"`
}

type apiProposal struct {
	Slug string `json:"slug"`
	speciesFacts
	BaseIntervalDays int                `json:"base_interval_days"`
	MinIntervalDays  int                `json:"min_interval_days"`
	MaxIntervalDays  int                `json:"max_interval_days"`
	IdentifiedAs     string             `json:"identified_as"`
	Confidence       species.Confidence `json:"confidence" doc:"The model's own, that it has the right plant."`
	Alternatives     []string           `json:"alternatives" doc:"Other plants the description could mean."`
	Reasoning        string             `json:"reasoning"`
	Model            string             `json:"model"`
	Problems         fieldErrors        `json:"problems" doc:"What would be refused if it were posted as it is."`
	Existing         *apiSpecies        `json:"existing" doc:"A species that has its slug already."`
}

func (s *Server) apiStartDraft(c *apiCall, in newDraft) (apiDraft, error) {
	if !s.draftingEnabled() {
		return apiDraft{}, &refusal{Code: codeUnavailable, Message: "Drafting is not set up. Fill the species in by hand."}
	}
	req := species.Request{Name: strings.TrimSpace(in.Name)}
	if in.LabelText != nil {
		req.LabelText = strings.TrimSpace(*in.LabelText)
	}
	if in.Notes != nil {
		req.Notes = strings.TrimSpace(*in.Notes)
	}
	id, matches, err := s.startDraft(c.Context(), c.Actor, req, in.Anyway != nil && *in.Anyway)
	if err != nil {
		return apiDraft{}, err
	}
	if len(matches) > 0 {
		c.status = http.StatusOK
		out := apiDraft{State: stateMatched}
		for _, sp := range matches {
			out.Matches = append(out.Matches, c.apiSpecies(sp))
		}
		return out, nil
	}
	return apiDraft{ID: &id, State: statePending}, nil
}

func (s *Server) apiDraft(c *apiCall, _ nothing) (apiDraft, error) {
	job, ok := s.drafts.get(c.Household.ID, c.PathValue("draft"))
	if !ok {
		return apiDraft{}, notThere
	}
	out := apiDraft{ID: &job.ID, State: statePending}
	existing := func() *apiSpecies {
		if job.Existing == nil {
			return nil
		}
		sp := c.apiSpecies(*job.Existing)
		return &sp
	}
	switch job.State {
	case draftPending:
	case draftSaved:
		sp := c.apiSpecies(job.Result.Species)
		out.State, out.Species = stateSaved, &sp
	case draftExists:
		out.State, out.Species = stateExists, existing()
	case draftNeedsReview:
		res := job.Result
		sp := res.Species
		out.State = stateNeedsReview
		out.Proposal = &apiProposal{
			Slug: sp.Slug, speciesFacts: factsOf(sp),
			BaseIntervalDays: sp.BaseIntervalDays, MinIntervalDays: sp.MinIntervalDays, MaxIntervalDays: sp.MaxIntervalDays,
			IdentifiedAs: res.Proposal.IdentifiedAs, Confidence: res.Proposal.Confidence, Alternatives: res.Proposal.Alternatives,
			Reasoning: res.Proposal.Reasoning, Model: res.Model, Problems: checkSpecies(sp), Existing: existing(),
		}
	default:
		msg := draftFailureMessage(job.Err)
		out.State, out.Message = stateFailed, &msg
	}
	return out, nil
}
