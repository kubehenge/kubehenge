package ui

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const locationPoolNote = "People who may create clusters here may also create them there. Change this on the pool kubehenge/"

type locationBody struct {
	appliance.LocationRequest

	SignIn     appliance.LocationSignIn `json:"signIn"`
	Passphrase string                   `json:"passphrase"`
	Templates  bool                     `json:"templates"`
	Handle     string                   `json:"handle"`
}

type locationItem struct {
	ID          string             `json:"id"`
	DisplayName string             `json:"displayName"`
	URL         string             `json:"url"`
	Version     string             `json:"version,omitempty"`
	Unfinished  bool               `json:"unfinished,omitempty"`
	NeedsSignIn bool               `json:"needsSignIn,omitempty"`
	Conditions  []metav1.Condition `json:"conditions,omitempty"`
	Clusters    []string           `json:"clusters,omitempty"`
}

func (s *Server) locationRoutes(mux router) {
	mux.HandleFunc("GET /api/locations", s.signedIn(s.listLocations))
	mux.HandleFunc("GET /api/locations/choices", s.signedIn(s.places))
	mux.HandleFunc("POST /api/locations/certificate", s.signedIn(s.locationCertificate))
	mux.HandleFunc("POST /api/locations/form", s.signedIn(s.locationForm))
	mux.HandleFunc("POST /api/locations", s.signedIn(s.addLocation))
	mux.HandleFunc("PUT /api/locations/{id}", s.signedIn(s.changeLocation))
	mux.HandleFunc("DELETE /api/locations/{id}", s.signedIn(s.removeLocation))
	mux.HandleFunc("POST /api/locations/{id}/forget", s.signedIn(s.forgetLocation))
}

// locations answers no where this interface cannot look after further Proxmox VEs, or the person may not.
func (s *Server) locations(w http.ResponseWriter, r *http.Request, u user) (*appliance.LocationStore, bool) {
	if s.Appliance == nil {
		writeError(w, http.StatusNotFound, notManaged)
		return nil, false
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return nil, false
	}
	kube := s.currentKube()
	if kube == nil {
		writeError(w, http.StatusConflict, "there is no management cluster yet")
		return nil, false
	}
	return &appliance.LocationStore{Client: kube, Namespace: s.ClassNamespace, ClassNamespace: s.ClassNamespace}, true
}

func (s *Server) listLocations(w http.ResponseWriter, r *http.Request, u user) {
	store, ok := s.locations(w, r, u)
	if !ok {
		return
	}
	items, err := s.locationItems(r.Context(), store)
	if err != nil {
		s.Log.ErrorContext(r.Context(), "listing the locations", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"locations": items, "job": s.Appliance.LocationJob()})
}

func (s *Server) locationItems(ctx context.Context, store *appliance.LocationStore) ([]locationItem, error) {
	records, err := s.Appliance.Locations()
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	objects, err := store.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	byID := map[string]*locationItem{}
	for i := range records {
		rec := &records[i]
		byID[rec.ID] = &locationItem{
			ID: rec.ID, DisplayName: rec.Spec.DisplayName, URL: rec.Spec.URL,
			Unfinished: rec.Applied == "", NeedsSignIn: rec.Applied != "" && s.Appliance.AccountsBehind(rec),
		}
	}
	for i := range objects {
		l := objects[i]
		if strings.HasPrefix(l.ID, appliance.LocationProbeName) {
			continue
		}
		item := byID[l.ID]
		if item == nil {
			item = &locationItem{ID: l.ID}
			byID[l.ID] = item
		}
		item.DisplayName, item.URL, item.Version, item.Conditions = l.Spec.DisplayName, l.Spec.URL, l.Status.Version, l.Status.Conditions
	}
	out := make([]locationItem, 0, len(byID))
	for id, item := range byID {
		if item.Clusters, err = store.Clusters(ctx, id); err != nil {
			return nil, err //nolint:wrapcheck // says what failed
		}
		out = append(out, *item)
	}
	slices.SortFunc(out, func(a, b locationItem) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *Server) locationCertificate(w http.ResponseWriter, r *http.Request, u user) {
	if _, ok := s.locations(w, r, u); !ok {
		return
	}
	var req locationBody
	if !readObjectJSON(w, r, &req) {
		return
	}
	address, err := appliance.LocationURL(req.URL)
	if err == nil {
		var found *appliance.LocationCertificate
		if found, err = s.Appliance.ProbeCertificate(r.Context(), address); err == nil {
			writeJSON(w, http.StatusOK, found)
			return
		}
	}
	writeError(w, http.StatusUnprocessableEntity, err.Error())
}

// locationHost signs in to a further Proxmox VE with what the request carries, for this run only.
func locationHost(ctx context.Context, address string, req *locationBody) (*pve.Accounts, *pve.Ticket, error) {
	accounts, err := pve.NewAccounts(pve.Config{URL: address, Insecure: req.Insecure, Remote: &pve.Remote{CA: []byte(req.CACertificate)}})
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // says what failed
	}
	if !req.SignIn.Given() {
		return nil, nil, appliance.ErrLocationSignIn
	}
	ticket, err := req.SignIn.Ticket(ctx, accounts)
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // says what failed
	}
	return accounts, ticket, nil
}

type locationPlan struct {
	record *appliance.LocationRecord
	form   *appliance.LocationForm
	signIn *formSignIn
}

// planLocation reads a Proxmox VE that is to be added, and says why it cannot be before anything is asked.
func (s *Server) planLocation(ctx context.Context, store *appliance.LocationStore, person string, req *locationBody) (*locationPlan, error) {
	address, err := appliance.LocationURL(req.URL)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	req.URL = address
	unfinished, err := s.notYetAdded(ctx, store, address, "")
	if err != nil {
		return nil, err
	}
	at := signInAt{person: person, address: address, ca: req.CACertificate, insecure: req.Insecure}
	signIn, held := s.formSignIns.take(req.Handle, at)
	if !held {
		signIn = &formSignIn{at: at}
		if signIn.host, signIn.ticket, err = locationHost(ctx, address, req); err != nil {
			return nil, err
		}
	}
	host, ticket := signIn.host, signIn.ticket
	found, err := appliance.InspectLocation(ctx, host, ticket)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	if unfinished == nil && found.HoldsKubehenge() {
		return nil, errors.New("it already has the pools, roles or users of a Kubehenge")
	}
	if unfinished != nil && req.ID == "" {
		req.ID = unfinished.ID
	}
	form := appliance.FillLocation(found, &req.LocationRequest)
	record, err := s.Appliance.NewLocationRecord(form.Answers.ID)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	record.Apply(found, &form.Answers)
	if err = s.nameFree(ctx, store, record.ID, address); err != nil {
		return nil, err
	}
	if err = store.Reaches(ctx, &record.Spec); err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	form.Makes, form.Note = record.Objects(), locationPoolNote+record.ID+"."
	return &locationPlan{record: record, form: form, signIn: signIn}, nil
}

// notYetAdded refuses an address that is a location already, and returns the record of a run that stopped half way.
// A location that is changed gives itself, and no other may hold the address.
func (s *Server) notYetAdded(ctx context.Context, store *appliance.LocationStore, address, self string) (*appliance.LocationRecord, error) {
	added := errors.New("this Proxmox VE is added already")
	for _, own := range s.Appliance.Endpoints() {
		if u, err := appliance.LocationURL(own); err == nil && u == address {
			return nil, added
		}
	}
	records, err := s.Appliance.Locations()
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	var unfinished *appliance.LocationRecord
	for i := range records {
		if records[i].Spec.URL != address || records[i].ID == self {
			continue
		}
		if records[i].Applied != "" {
			return nil, added
		}
		unfinished = &records[i]
	}
	objects, err := store.List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}
	for i := range objects {
		l := objects[i]
		ours := l.ID == self || unfinished != nil && unfinished.ID == l.ID
		if u, err := appliance.LocationURL(l.Spec.URL); err == nil && u == address && !ours && !strings.HasPrefix(l.ID, appliance.LocationProbeName) {
			return nil, added
		}
	}
	if self != "" && unfinished != nil {
		return nil, added
	}
	return unfinished, nil
}

func (s *Server) nameFree(ctx context.Context, store *appliance.LocationStore, id, address string) error {
	taken := errors.New("the name " + id + " is taken: give another")
	rec, err := s.Appliance.Location(id)
	switch {
	case err == nil && rec.Spec.URL != address:
		return taken
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return err //nolint:wrapcheck // says what failed
	}
	l, err := store.Read(ctx, id)
	if err == nil && l != nil {
		return taken
	}
	return err //nolint:wrapcheck // says what failed
}

func (s *Server) readLocationRequest(w http.ResponseWriter, r *http.Request, u user) (*appliance.LocationStore, *locationBody, bool) {
	store, ok := s.locations(w, r, u)
	if !ok {
		return nil, nil, false
	}
	req := &locationBody{}
	if !readObjectJSON(w, r, req) {
		return nil, nil, false
	}
	if err := s.Appliance.Idle(); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return nil, nil, false
	}
	return store, req, true
}

func (s *Server) locationForm(w http.ResponseWriter, r *http.Request, u user) {
	store, req, ok := s.readLocationRequest(w, r, u)
	if !ok {
		return
	}
	plan, err := s.planLocation(r.Context(), store, u.ticket.Username, req)
	if err != nil {
		s.locationRefused(w, r, err)
		return
	}
	plan.form.Handle = s.formSignIns.keep(plan.signIn)
	writeJSON(w, http.StatusOK, plan.form)
}

func (s *Server) locationRefused(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[*pve.APIError](err); ok {
		s.Log.ErrorContext(r.Context(), "a further Proxmox VE refused a request", "error", err)
	}
	writeError(w, http.StatusUnprocessableEntity, pve.Reason(err))
}

func (s *Server) addLocation(w http.ResponseWriter, r *http.Request, u user) {
	store, req, ok := s.readLocationRequest(w, r, u)
	if !ok {
		return
	}
	plan, err := s.planLocation(r.Context(), store, u.ticket.Username, req)
	if err == nil {
		err = plan.form.Open()
	}
	if err != nil {
		s.locationRefused(w, r, err)
		return
	}
	answer := map[string]any{"makes": plan.form.Makes, "note": plan.form.Note}
	s.startLocation(w, r, u, req, answer, s.applyLocation(store, plan.record, plan.signIn.ticket, req.Passphrase))
}

type locationRun func(context.Context, *appliance.Job) error

func (s *Server) applyLocation(store *appliance.LocationStore, record *appliance.LocationRecord, ticket *pve.Ticket, passphrase string) locationRun {
	return func(ctx context.Context, j *appliance.Job) error {
		return s.Appliance.ApplyChange(ctx, j, &appliance.LocationChange{Record: record, Store: store, Ticket: ticket, Passphrase: passphrase})
	}
}

func (s *Server) startLocation(w http.ResponseWriter, r *http.Request, u user, req *locationBody, answer map[string]any, run locationRun) {
	err := s.Appliance.StartLocation(u.ticket, req.LocationRequest, func(ctx context.Context, j *appliance.Job) error { //nolint:contextcheck // the job outlives the request on purpose
		j.Hide(req.SignIn.Password, req.SignIn.Token, req.Passphrase)
		return run(ctx, j)
	})
	switch {
	case jobConflict(err):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.WarnContext(r.Context(), "a change to a further Proxmox VE started", "user", u.ticket.Username, "location", req.ID, "method", r.Method)
	answer["job"] = s.Appliance.LocationJob()
	writeJSON(w, http.StatusAccepted, answer)
}

func (s *Server) forgetLocation(w http.ResponseWriter, r *http.Request, u user) {
	store, req, ok := s.readLocationRequest(w, r, u)
	if !ok {
		return
	}
	id := r.PathValue("id")
	record, object, ok := s.known(w, r, store, id)
	if !ok {
		return
	}
	var addresses []string
	var ready bool
	if object != nil {
		addresses = append([]string{object.Spec.URL}, object.Spec.FallbackURLs...)
		ready = meta.IsStatusConditionTrue(object.Status.Conditions, provisioner.LocationReachable)
	}
	if record != nil {
		addresses = append(append(addresses, record.Spec.URL), record.Spec.FallbackURLs...)
	}
	answers := func(address string) bool {
		u, err := appliance.LocationURL(address)
		return err == nil && appliance.LocationAnswers(r.Context(), u)
	}
	if ready || slices.ContainsFunc(slices.Compact(addresses), answers) {
		writeError(w, http.StatusConflict, "it still answers: remove it instead")
		return
	}
	req.ID = id
	s.startLocation(w, r, u, req, map[string]any{}, func(ctx context.Context, j *appliance.Job) error {
		return s.Appliance.AbandonLocation(ctx, j, store, id, u.ticket.Username)
	})
}

// known reads a location's record and object. Either may be missing, not both.
func (s *Server) known(w http.ResponseWriter, r *http.Request, store *appliance.LocationStore, id string) (*appliance.LocationRecord, *provisioner.Location, bool) {
	if !appliance.ValidLocationID(id) {
		writeError(w, http.StatusNotFound, "no such Proxmox VE")
		return nil, nil, false
	}
	record, err := s.Appliance.Location(id)
	if errors.Is(err, fs.ErrNotExist) {
		record, err = nil, nil
	}
	var object *provisioner.Location
	if err == nil {
		object, err = store.Read(r.Context(), id)
	}
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	case record == nil && object == nil:
		writeError(w, http.StatusNotFound, "no such Proxmox VE")
	default:
		return record, object, true
	}
	return nil, nil, false
}

// changedRecord puts a change on what is kept. A Proxmox VE added without the appliance has its object alone.
func changedRecord(record *appliance.LocationRecord, object *provisioner.Location, req *locationBody) (*appliance.LocationRecord, error) {
	if record == nil {
		record = &appliance.LocationRecord{ID: object.ID, Spec: object.Spec}
	}
	spec := &record.Spec
	before := spec.URL
	if req.URL != "" {
		address, err := appliance.LocationURL(req.URL)
		if err != nil {
			return nil, err //nolint:wrapcheck // says what failed
		}
		spec.URL = address
	}
	if req.DisplayName != "" {
		spec.DisplayName = req.DisplayName
	}
	if req.ClusterURL != "" {
		spec.ClusterURL = req.ClusterURL
	}
	switch {
	case req.CACertificate != "":
		spec.CACertificate, spec.Insecure = req.CACertificate, false
	case req.Insecure:
		spec.CACertificate, spec.Insecure = "", true
	case req.Trusted || spec.URL != before:
		spec.CACertificate, spec.Insecure = "", false
	}
	req.ID, req.URL, req.CACertificate, req.Insecure = record.ID, spec.URL, spec.CACertificate, spec.Insecure
	return record, nil
}

// checkMove tries a new address or certificate from the management cluster before anything is written.
func (s *Server) checkMove(ctx context.Context, store *appliance.LocationStore, before *provisioner.LocationSpec, record *appliance.LocationRecord, signIn *appliance.LocationSignIn) error {
	to := &record.Spec
	if to.URL == before.URL && to.CACertificate == before.CACertificate && to.Insecure == before.Insecure {
		return nil
	}
	if to.URL != before.URL {
		if _, err := s.notYetAdded(ctx, store, to.URL, record.ID); err != nil {
			return err
		}
	}
	if err := store.Reaches(ctx, to); err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	if signIn.Given() {
		return nil
	}
	return store.TokenHolds(ctx, to, record.ID) //nolint:wrapcheck // says what failed
}

func (s *Server) changeLocation(w http.ResponseWriter, r *http.Request, u user) {
	store, req, ok := s.readLocationRequest(w, r, u)
	if !ok {
		return
	}
	record, object, ok := s.known(w, r, store, r.PathValue("id"))
	if !ok {
		return
	}
	kept := record != nil
	var before provisioner.LocationSpec
	if kept {
		before = record.Spec
	} else {
		before = object.Spec
	}
	record, err := changedRecord(record, object, req)
	if err == nil {
		err = s.checkMove(r.Context(), store, &before, record, &req.SignIn)
	}
	if err != nil {
		s.locationRefused(w, r, err)
		return
	}
	var ticket *pve.Ticket
	if req.SignIn.Given() {
		if !kept {
			writeError(w, http.StatusConflict, "the appliance did not make its accounts, so it cannot change them")
			return
		}
		if _, ticket, err = locationHost(r.Context(), record.Spec.URL, req); err != nil {
			s.locationRefused(w, r, err)
			return
		}
	}
	run := s.applyLocation(store, record, ticket, req.Passphrase)
	if !kept {
		run = func(ctx context.Context, _ *appliance.Job) error { return store.Write(ctx, record) }
	}
	s.startLocation(w, r, u, req, map[string]any{}, run)
}

func (s *Server) removeLocation(w http.ResponseWriter, r *http.Request, u user) {
	store, req, ok := s.readLocationRequest(w, r, u)
	if !ok {
		return
	}
	id := r.PathValue("id")
	record, _, ok := s.known(w, r, store, id)
	if !ok {
		return
	}
	if err := store.NeedsClusterFree(r.Context(), id); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	removal := &appliance.LocationRemoval{ID: id, Record: record, Store: store, Passphrase: req.Passphrase, Templates: req.Templates}
	if record != nil && s.Appliance.HasLocationState(id) {
		req.CACertificate, req.Insecure = record.Spec.CACertificate, record.Spec.Insecure
		host, ticket, err := locationHost(r.Context(), record.Spec.URL, req)
		if err != nil {
			s.locationRefused(w, r, err)
			return
		}
		removal.Guests, removal.Ticket = host, ticket
	}
	req.ID = id
	s.startLocation(w, r, u, req, map[string]any{}, func(ctx context.Context, j *appliance.Job) error {
		return s.Appliance.RemoveLocation(ctx, j, removal)
	})
}
