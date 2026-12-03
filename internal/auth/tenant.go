package auth

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Tenant is an isolated organization sharing model credentials and a concurrent cloud-computer quota.
type Tenant struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	OwnerID   string            `json:"owner_id"`
	MaxSlots  int               `json:"max_slots"`
	Roles     map[string]string `json:"roles"`
	CreatedAt time.Time         `json:"created_at"`
}

// TenantMember is a user visible to tenant owners and admins.
type TenantMember struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

// TenantView is the tenant payload returned to the signed-in user.
type TenantView struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Role     string         `json:"role"`
	MaxSlots int            `json:"max_slots"`
	Members  []TenantMember `json:"members,omitempty"`
}

// TenantSummary is the platform-admin listing of every tenant on this deployment.
type TenantSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	OwnerID  string `json:"owner_id"`
	MaxSlots int    `json:"max_slots"`
	Members  int    `json:"members"`
}

func (s *Store) publicize(u User) User {
	u.PasswordHash = ""
	if t, ok := s.tenants[u.TenantID]; ok {
		u.TenantName = t.Name
		u.TenantRole = t.Roles[u.ID]
		u.TenantMaxSlots = t.MaxSlots
	}
	return u
}

func (s *Store) attachPersonalTenantLocked(userID string) {
	u, ok := s.users[userID]
	if !ok {
		return
	}
	if u.TenantID != "" {
		if _, exists := s.tenants[u.TenantID]; exists {
			return
		}
	}
	if s.tenants == nil {
		s.tenants = map[string]Tenant{}
	}
	tid, err := generateTenantID()
	if err != nil {
		return
	}
	name := strings.TrimSpace(u.DisplayName)
	if name == "" {
		name = "Personal"
	}
	created := u.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	s.tenants[tid] = Tenant{
		ID:        tid,
		Name:      name,
		OwnerID:   userID,
		MaxSlots:  s.defaultSlots,
		Roles:     map[string]string{userID: "owner"},
		CreatedAt: created,
	}
	u.TenantID = tid
	s.users[userID] = u
}

func generateTenantID() (string, error) {
	id, err := generateUserID()
	if err != nil {
		return "", err
	}
	return "t_" + strings.TrimPrefix(id, "u_"), nil
}

// TenantIDFor resolves the tenant that owns a sandbox user.
func (s *Store) TenantIDFor(userID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[userID]
	if !ok {
		return ""
	}
	return u.TenantID
}

// QuotaFor reports the tenant id and concurrent slot cap used by the scheduler.
func (s *Store) QuotaFor(userID string) (string, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[userID]
	if !ok || u.TenantID == "" {
		return "", 0
	}
	t, ok := s.tenants[u.TenantID]
	if !ok {
		return u.TenantID, 0
	}
	return t.ID, t.MaxSlots
}

// VisibleSandboxIDs returns sandbox user ids the caller may see. Members see only themselves.
func (s *Store) VisibleSandboxIDs(u User) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tenants[u.TenantID]
	if !ok {
		return []string{u.ID}
	}
	role := t.Roles[u.ID]
	if role != "owner" && role != "admin" {
		return []string{u.ID}
	}
	ids := make([]string, 0, len(t.Roles))
	for id := range t.Roles {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// TenantFor returns the caller's tenant. Member emails are included for owners and tenant admins.
func (s *Store) TenantFor(u User) (TenantView, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tenants[u.TenantID]
	if !ok {
		return TenantView{}, ErrNotFound
	}
	role := t.Roles[u.ID]
	view := TenantView{ID: t.ID, Name: t.Name, Role: role, MaxSlots: t.MaxSlots}
	if role == "owner" || role == "admin" {
		view.Members = s.memberListLocked(t)
	}
	return view, nil
}

func (s *Store) memberListLocked(t Tenant) []TenantMember {
	members := make([]TenantMember, 0, len(t.Roles))
	for id, role := range t.Roles {
		u := s.users[id]
		members = append(members, TenantMember{
			ID:          id,
			Email:       u.Email,
			DisplayName: u.DisplayName,
			Role:        role,
		})
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Email < members[j].Email })
	return members
}

func (s *Store) requireTenantManagerLocked(actor User) (Tenant, error) {
	t, ok := s.tenants[actor.TenantID]
	if !ok {
		return Tenant{}, ErrNotFound
	}
	role := t.Roles[actor.ID]
	if role != "owner" && role != "admin" {
		return Tenant{}, ErrForbidden
	}
	return t, nil
}

// RenameTenant updates the tenant display name.
func (s *Store) RenameTenant(actor User, name string) (TenantView, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return TenantView{}, fmt.Errorf("%w: tenant name must be 1-80 characters", ErrInvalidInput)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.requireTenantManagerLocked(actor)
	if err != nil {
		return TenantView{}, err
	}
	t.Name = name
	s.tenants[t.ID] = t
	if err := s.saveLocked(); err != nil {
		return TenantView{}, err
	}
	return TenantView{ID: t.ID, Name: t.Name, Role: t.Roles[actor.ID], MaxSlots: t.MaxSlots, Members: s.memberListLocked(t)}, nil
}

// AddMember moves a sole personal-tenant user into the actor's tenant.
func (s *Store) AddMember(actor User, rawEmail string) (TenantView, error) {
	email, err := normalizeEmail(rawEmail)
	if err != nil {
		return TenantView{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.requireTenantManagerLocked(actor)
	if err != nil {
		return TenantView{}, err
	}
	targetID, ok := s.byEmail[email]
	if !ok {
		return TenantView{}, ErrNotFound
	}
	if targetID == actor.ID {
		return TenantView{}, fmt.Errorf("%w: cannot invite yourself", ErrInvalidInput)
	}
	target := s.users[targetID]
	if target.TenantID == t.ID {
		return TenantView{}, fmt.Errorf("%w: user is already in this tenant", ErrInvalidInput)
	}
	old, oldOK := s.tenants[target.TenantID]
	if oldOK && (len(old.Roles) != 1 || old.Roles[targetID] != "owner") {
		return TenantView{}, ErrUserInOtherTenant
	}
	if t.Roles == nil {
		t.Roles = map[string]string{}
	}
	t.Roles[targetID] = "member"
	s.tenants[t.ID] = t
	if oldOK {
		delete(s.tenants, old.ID)
	}
	target.TenantID = t.ID
	s.users[targetID] = target
	if err := s.saveLocked(); err != nil {
		return TenantView{}, err
	}
	return TenantView{ID: t.ID, Name: t.Name, Role: t.Roles[actor.ID], MaxSlots: t.MaxSlots, Members: s.memberListLocked(t)}, nil
}

// RemoveMember detaches a non-owner member and gives them a new personal tenant.
func (s *Store) RemoveMember(actor User, memberID string) (TenantView, error) {
	memberID = strings.TrimSpace(memberID)
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.requireTenantManagerLocked(actor)
	if err != nil {
		return TenantView{}, err
	}
	role, ok := t.Roles[memberID]
	if !ok {
		return TenantView{}, ErrNotFound
	}
	if role == "owner" || memberID == t.OwnerID {
		return TenantView{}, fmt.Errorf("%w: cannot remove the tenant owner", ErrForbidden)
	}
	delete(t.Roles, memberID)
	s.tenants[t.ID] = t
	if u, exists := s.users[memberID]; exists {
		u.TenantID = ""
		s.users[memberID] = u
		s.attachPersonalTenantLocked(memberID)
	}
	if err := s.saveLocked(); err != nil {
		return TenantView{}, err
	}
	t = s.tenants[t.ID]
	return TenantView{ID: t.ID, Name: t.Name, Role: t.Roles[actor.ID], MaxSlots: t.MaxSlots, Members: s.memberListLocked(t)}, nil
}

// ListTenants returns every tenant. Platform admins only.
func (s *Store) ListTenants(actor User) ([]TenantSummary, error) {
	if actor.Role != "admin" {
		return nil, ErrForbidden
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TenantSummary, 0, len(s.tenants))
	for _, t := range s.tenants {
		out = append(out, TenantSummary{
			ID:       t.ID,
			Name:     t.Name,
			OwnerID:  t.OwnerID,
			MaxSlots: t.MaxSlots,
			Members:  len(t.Roles),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// SetTenantQuota sets a tenant's concurrent cloud-computer cap. Platform admins only. Zero means host-limited.
func (s *Store) SetTenantQuota(actor User, tenantID string, slots int) (TenantSummary, error) {
	if actor.Role != "admin" {
		return TenantSummary{}, ErrForbidden
	}
	if slots < 0 || slots > 10000 {
		return TenantSummary{}, fmt.Errorf("%w: max_slots out of range", ErrInvalidInput)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tenants[tenantID]
	if !ok {
		return TenantSummary{}, ErrNotFound
	}
	t.MaxSlots = slots
	s.tenants[tenantID] = t
	if err := s.saveLocked(); err != nil {
		return TenantSummary{}, err
	}
	return TenantSummary{ID: t.ID, Name: t.Name, OwnerID: t.OwnerID, MaxSlots: t.MaxSlots, Members: len(t.Roles)}, nil
}
