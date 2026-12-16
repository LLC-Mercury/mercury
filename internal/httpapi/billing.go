package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"mercury/internal/billing"
	"mercury/internal/identity"
)

// Plans, quotas and billing. Limits are enforced by a single call at each
// place that creates something (see planGate); the operator's endpoints sit
// under /api/v1/operator, the orbit's own plan under /orbits/{id}/plan.

func (s *Server) registerBilling(api routeMux) {
	if s.d.Billing == nil {
		return
	}
	const op = "/api/v1/operator"
	api.HandleFunc("GET "+op+"/plans", s.operator(s.opListPlans))
	api.HandleFunc("POST "+op+"/plans", s.operator(s.opCreatePlan))
	api.HandleFunc("PUT "+op+"/plans/{planID}", s.operator(s.opUpdatePlan))
	api.HandleFunc("DELETE "+op+"/plans/{planID}", s.operator(s.opDeletePlan))
	api.HandleFunc("GET "+op+"/orbits", s.operator(s.opListOrbits))
	api.HandleFunc("PUT "+op+"/orbits/{orbitID}/plan", s.operator(s.opSetOrbitPlan))

	const o = "/api/v1/orbits/{orbitID}"
	api.HandleFunc("GET "+o+"/plan", s.authed(s.getOrbitPlan))
	api.HandleFunc("POST "+o+"/billing/checkout", s.authed(s.billingCheckout))
	api.HandleFunc("POST "+o+"/billing/portal", s.authed(s.billingPortal))
	api.HandleFunc("POST /api/v1/billing/stripe/webhook", s.stripeWebhook)
}

// operator allows only the instance's operators (MERCURY_OPERATOR_EMAILS).
func (s *Server) operator(h http.HandlerFunc) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request) {
		if !s.d.Billing.IsOperator(r.Context(), accountID(r)) {
			writeError(w, http.StatusForbidden, "operator_only", "only the operator of this Mercury can do this")
			return
		}
		h(w, r)
	})
}

// planGate refuses a request that would pass a limit of the orbit's plan. Call
// it before creating something; it writes the answer and returns false when
// the request must stop. add is how many items are about to be created (bytes
// for billing.LimitStorage). It only speaks for signed-in editors of the orbit:
// for anyone else it lets the request on, and the handler's own permission
// check answers. Without a billing service, or a plan, nothing is limited.
func (s *Server) planGate(w http.ResponseWriter, r *http.Request, orbitID, limit string, add int64) bool {
	if s.d.Billing == nil {
		return true
	}
	role, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r))
	if err != nil || role == identity.RoleViewer {
		return true
	}
	return s.planCheck(w, r, s.d.Billing.Check(r.Context(), orbitID, limit, add))
}

// planCheck writes the plan_limit answer for a billing error and returns
// whether the request may go on.
func (s *Server) planCheck(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return true
	}
	if !s.writePlanLimit(w, r, err) {
		s.d.Log.Error("plan check failed", "path", redactPath(r.URL.Path), "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
	return false
}

// outsider reports whether the caller is not a member of the orbit: a visitor
// of a public page, a service API key, or a webhook. Such callers are told
// that a limit was reached, not what the orbit's plan or usage is.
func outsider(r *http.Request) bool {
	return r.PathValue("code") != "" || strings.HasPrefix(r.URL.Path, "/api/v1/service/") || strings.HasPrefix(r.URL.Path, "/api/v1/hooks/")
}

const planLimitOutsiderMessage = "this service has reached its limit, try again later"

// planLimitBody is the plan_limit answer for err (a *billing.LimitError
// anywhere in it): the full numbers for the console, only code and a generic
// message for outsiders.
func planLimitBody(r *http.Request, err error) (map[string]any, bool) {
	var le *billing.LimitError
	if !errors.As(err, &le) {
		return nil, false
	}
	if outsider(r) {
		return map[string]any{"code": "plan_limit", "message": planLimitOutsiderMessage}, true
	}
	return map[string]any{"code": "plan_limit", "message": le.Error(), "limit": le.Limit, "used": le.Used, "max": le.Max, "plan": le.Plan}, true
}

// writePlanLimit answers a *billing.LimitError (anywhere in err) as 402
// plan_limit; it reports whether err was one.
func (s *Server) writePlanLimit(w http.ResponseWriter, r *http.Request, err error) bool {
	body, ok := planLimitBody(r, err)
	if ok {
		writeJSON(w, http.StatusPaymentRequired, map[string]any{"error": body})
	}
	return ok
}

// planLimitEvent is the same answer as a stream event.
func planLimitEvent(r *http.Request, err error) (map[string]any, bool) {
	return planLimitBody(r, err)
}

func (s *Server) billingError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *billing.ValidationError
	switch {
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]apiError{"error": {Code: "validation", Message: ve.Message, Field: ve.Field, Reason: ve.Reason}})
	case errors.Is(err, billing.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, billing.ErrNameTaken):
		writeError(w, http.StatusConflict, "plan_name_taken", "another plan has this name")
	case errors.Is(err, billing.ErrInUse):
		writeError(w, http.StatusConflict, "plan_in_use", "orbits still use this plan: move them first")
	case errors.Is(err, billing.ErrStripeOff):
		writeError(w, http.StatusNotFound, "stripe_off", "online payment is not set up on this server")
	case errors.Is(err, billing.ErrNoPrice):
		writeError(w, http.StatusConflict, "plan_no_price", "this plan is not for sale online")
	case errors.Is(err, billing.ErrNoCustomer):
		writeError(w, http.StatusConflict, "no_subscription", "this orbit has no subscription yet")
	case errors.Is(err, billing.ErrStripe):
		s.d.Log.Warn("stripe call failed", "err", err)
		writeError(w, http.StatusBadGateway, "stripe_error", "the payment service did not answer, try again")
	default:
		s.identityError(w, r, err)
	}
}

// ---- operator ----

func (s *Server) opListPlans(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Billing.Plans(r.Context())
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "stripe": s.d.Billing.StripeEnabled()})
}

func (s *Server) opCreatePlan(w http.ResponseWriter, r *http.Request) {
	in := billing.PlanInput{PublicPages: true, HideBranding: true}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	p, err := s.d.Billing.CreatePlan(r.Context(), in)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	s.audit(r, "", "plan.create", p.ID, map[string]any{"name": p.Name})
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) opUpdatePlan(w http.ResponseWriter, r *http.Request) {
	in := billing.PlanInput{PublicPages: true, HideBranding: true}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	p, err := s.d.Billing.UpdatePlan(r.Context(), r.PathValue("planID"), in)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	s.audit(r, "", "plan.update", p.ID, map[string]any{"name": p.Name})
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) opDeletePlan(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Billing.DeletePlan(r.Context(), r.PathValue("planID")); err != nil {
		s.billingError(w, r, err)
		return
	}
	s.audit(r, "", "plan.delete", r.PathValue("planID"), nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) opListOrbits(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	list, total, err := s.d.Billing.Orbits(r.Context(), q.Get("q"), limit, max(offset, 0))
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "total": total})
}

func (s *Server) opSetOrbitPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PlanID string `json:"plan_id"` // empty: back to the default plan
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	from, to, err := s.d.Billing.SetOrbitPlan(r.Context(), orbitID, in.PlanID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	s.audit(r, orbitID, "plan.change", in.PlanID, map[string]any{"from": from, "to": to, "by": "operator"})
	s.publishOrbit(orbitID, "plan.updated", map[string]string{"plan": to})
	w.WriteHeader(http.StatusNoContent)
}

// ---- the orbit's own plan ----

type planView struct {
	Plan      *billing.Plan  `json:"plan"` // null: no limits
	Own       bool           `json:"own"`  // set for this orbit, not the default
	Usage     billing.Usage  `json:"usage"`
	Month     string         `json:"month"`
	ResetsAt  string         `json:"resets_at"`
	Stripe    bool           `json:"stripe"`           // online payment is set up
	CanManage bool           `json:"can_manage"`       // the orbit has a subscription to manage
	Offers    []billing.Plan `json:"offers,omitempty"` // plans for sale online
}

func (s *Server) getOrbitPlan(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	role, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return
	}
	e, err := s.d.Billing.PlanOf(r.Context(), orbitID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	u, err := s.d.Billing.UsageOf(r.Context(), orbitID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	mon, resets := billing.Month(s.d.Billing.Now())
	v := planView{Plan: e.Plan, Own: e.Own, Usage: u, Month: mon, ResetsAt: resets.Format("2006-01-02T15:04:05Z"), Stripe: s.d.Billing.StripeEnabled()}
	if v.Stripe && role == identity.RoleOwner {
		v.CanManage, _ = s.d.Billing.HasSubscription(r.Context(), orbitID)
		all, err := s.d.Billing.Plans(r.Context())
		if err != nil {
			s.billingError(w, r, err)
			return
		}
		for _, p := range all {
			if p.StripePriceID != "" {
				p.StripePriceID = "" // not for the browser
				p.Orbits = 0
				v.Offers = append(v.Offers, p)
			}
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) ownerOnly(w http.ResponseWriter, r *http.Request, orbitID string) bool {
	role, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r))
	if err != nil {
		s.identityError(w, r, err)
		return false
	}
	if role != identity.RoleOwner {
		s.identityError(w, r, identity.ErrForbidden)
		return false
	}
	return true
}

func (s *Server) billingCheckout(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PlanID string `json:"plan_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	orbitID := r.PathValue("orbitID")
	if !s.ownerOnly(w, r, orbitID) {
		return
	}
	u, err := s.d.Billing.Checkout(r.Context(), orbitID, in.PlanID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": u})
}

func (s *Server) billingPortal(w http.ResponseWriter, r *http.Request) {
	orbitID := r.PathValue("orbitID")
	if !s.ownerOnly(w, r, orbitID) {
		return
	}
	u, err := s.d.Billing.Portal(r.Context(), orbitID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": u})
}

// stripeWebhook takes Stripe's events. The signature over the raw body is the
// only authentication; a bad one is refused before anything is read further.
func (s *Server) stripeWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.d.Billing.StripeEnabled() {
		writeError(w, http.StatusNotFound, "stripe_off", "online payment is not set up on this server")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "unreadable body")
		return
	}
	c, err := s.d.Billing.HandleWebhook(r.Context(), r.Header.Get("Stripe-Signature"), body)
	if errors.Is(err, billing.ErrBadSignature) {
		writeError(w, http.StatusBadRequest, "bad_signature", "invalid signature")
		return
	}
	if errors.Is(err, billing.ErrBadEvent) {
		// Signed but not an event: a retry would fail the same way.
		writeError(w, http.StatusBadRequest, "bad_event", "unreadable event")
		return
	}
	if err != nil {
		s.d.Log.Error("stripe webhook failed", "err", err)
		// Stripe retries on 5xx, which is what we want for a database hiccup.
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	if c != nil {
		if err := s.d.Identity.Audit(r.Context(), c.OrbitID, "", "plan.change", c.To, map[string]any{"from": c.From, "to": c.To, "by": "stripe", "event": c.Event}); err != nil {
			s.d.Log.Error("audit write failed", "action", "plan.change", "err", err)
		}
		s.publishOrbit(c.OrbitID, "plan.updated", map[string]string{"plan": c.To})
	}
	w.WriteHeader(http.StatusNoContent)
}

// inviteSeat is planGate for someone accepting an invitation: they are not a
// member yet, so the orbit comes from the invitation. A bad token passes, and
// the accept handler answers it.
func (s *Server) inviteSeat(w http.ResponseWriter, r *http.Request) bool {
	if s.d.Billing == nil {
		return true
	}
	orbitID, err := s.d.Identity.InviteOrbit(r.Context(), r.PathValue("token"))
	if err != nil {
		return true
	}
	if _, err := s.d.Identity.Role(r.Context(), orbitID, accountID(r)); err == nil {
		return true // already a member: the accept handler says so
	}
	return s.planCheck(w, r, s.d.Billing.CheckSeat(r.Context(), orbitID))
}
