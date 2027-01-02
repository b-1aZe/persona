package readmodel

// Plan is what a read takes of a plan: whether it started, and its tasks. It is read-only once made, so the rows of a
// list share one.
type Plan struct {
	started bool
	items   []PlanItem
}

// PlanItem is what a read takes of one task of a plan. The zero PlanItem waits for nothing.
type PlanItem struct {
	todoID, requestGate   string
	after                 []string
	ownerStarted, dueAuto bool
}

// NewPlan makes a plan of its tasks' facts.
func NewPlan(started bool, items []PlanItem) *Plan { return &Plan{started: started, items: items} }

// NewPlanItem makes a task of a plan: the to-do it is for, the request whose review gates it, and its prerequisites.
func NewPlanItem(todoID, requestGate string, after []string) PlanItem {
	return PlanItem{todoID: todoID, requestGate: requestGate, after: after}
}

// StartedByOwner marks a task the owner started, whose own prerequisites still hold it.
func (i PlanItem) StartedByOwner(yes bool) PlanItem {
	i.ownerStarted = yes
	return i
}

// DueByEstimate marks a task whose due date came from the plan's estimate.
func (i PlanItem) DueByEstimate(yes bool) PlanItem {
	i.dueAuto = yes
	return i
}

// For is the request that gates to-do id's task and the task's prerequisites; ok is false when the plan has not started
// or holds no such task.
func (p *Plan) For(id string) (requestGate string, after []string, ok bool) {
	if p == nil || !p.started {
		return "", nil, false
	}
	for i := range p.items {
		if it := &p.items[i]; it.todoID == id {
			return it.requestGate, it.after, true
		}
	}
	return "", nil, false
}

// OwnerAfter are the prerequisites of piece's task under request root, when the owner started it.
func (p *Plan) OwnerAfter(piece, root string) []string {
	if p == nil || !p.started {
		return nil
	}
	for i := range p.items {
		if it := &p.items[i]; it.todoID == piece && it.requestGate == root && it.ownerStarted {
			return it.after
		}
	}
	return nil
}
