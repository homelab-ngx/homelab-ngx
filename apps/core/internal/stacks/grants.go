package stacks

// Grant view and diff helpers for API responses (StackGrant and
// StackGrantChange). Declined grant rules and filtering live in enabled.go.

func toStackGrantFields(fields []GrantField) []StackGrantField {
	out := make([]StackGrantField, len(fields))
	for i, f := range fields {
		out[i] = StackGrantField{Name: f.Name, Value: f.Value}
	}
	return out
}

func toStackGrant(g Grant) StackGrant {
	return StackGrant{
		Key:             g.Key,
		Kind:            StackGrantKind(g.Kind),
		Subject:         g.Subject,
		Fields:          toStackGrantFields(g.Fields),
		Reason:          g.Reason,
		MayFail:         g.MayFail(),
		RequiresRestart: g.RequiresRestart(),
	}
}

func grantFieldVal(g Grant, name string) (string, bool) {
	for _, f := range g.Fields {
		if f.Name == name {
			return f.Value, true
		}
	}
	return "", false
}

func sameGrantFields(a, b []GrantField) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func unchangedFieldChanges(fields []GrantField) []StackGrantFieldChange {
	out := make([]StackGrantFieldChange, len(fields))
	for i, f := range fields {
		out[i] = StackGrantFieldChange{Name: f.Name, Value: f.Value}
	}
	return out
}

func diffGrantFields(oldF, newF []GrantField) []StackGrantFieldChange {
	oldByName := make(map[string]string, len(oldF))
	for _, f := range oldF {
		oldByName[f.Name] = f.Value
	}
	newByName := make(map[string]bool, len(newF))
	out := make([]StackGrantFieldChange, 0, len(newF)+len(oldF))
	for _, f := range newF {
		newByName[f.Name] = true
		if prev, ok := oldByName[f.Name]; ok {
			if prev != f.Value {
				p := prev
				out = append(out, StackGrantFieldChange{Name: f.Name, Value: f.Value, Old: &p})
			} else {
				out = append(out, StackGrantFieldChange{Name: f.Name, Value: f.Value})
			}
		} else {
			empty := ""
			out = append(out, StackGrantFieldChange{Name: f.Name, Value: f.Value, Old: &empty})
		}
	}
	for _, f := range oldF {
		if !newByName[f.Name] {
			prev := f.Value
			out = append(out, StackGrantFieldChange{Name: f.Name, Value: "", Old: &prev})
		}
	}
	return out
}

// grantChanges returns the grant differences between approved and next, per
// field: added, changed (with old and new on each changed field), and removed.
// Grants match first on exact key, then among remaining grants on (kind,
// subject), so a renamed announce entry shows as one changed row rather than
// one added and one removed.
func grantChanges(approved, next Manifest) []StackGrantChange {
	oldGrants := approved.Grants()
	newGrants := next.Grants()
	needSet := make(map[string]bool)
	for _, g := range NewGrants(approved, next) {
		needSet[g.Key] = true
	}

	matchedOld := make([]bool, len(oldGrants))
	matchedNew := make([]bool, len(newGrants))
	// changeByNew holds the change for newGrants[j], if any.
	changeByNew := make([]*StackGrantChange, len(newGrants))

	recordChanged := func(i, j int) {
		oldG, newG := oldGrants[i], newGrants[j]
		if oldG.Subject == newG.Subject && sameGrantFields(oldG.Fields, newG.Fields) && !needSet[newG.Key] {
			return
		}
		changeByNew[j] = &StackGrantChange{
			Change:          GrantChangeChanged,
			Key:             newG.Key,
			Kind:            StackGrantKind(newG.Kind),
			Subject:         newG.Subject,
			Fields:          diffGrantFields(oldG.Fields, newG.Fields),
			Reason:          newG.Reason,
			MayFail:         newG.MayFail(),
			RequiresRestart: newG.RequiresRestart(),
			NeedsApproval:   needSet[newG.Key],
		}
	}

	// Pass 1: exact key match.
	oldByKey := make(map[string]int, len(oldGrants))
	for i, g := range oldGrants {
		oldByKey[g.Key] = i
	}
	for j, newG := range newGrants {
		if i, ok := oldByKey[newG.Key]; ok && !matchedOld[i] {
			matchedOld[i] = true
			matchedNew[j] = true
			recordChanged(i, j)
		}
	}

	// Pass 2: match remaining grants by (kind, subject).
	type kindSubject struct{ kind, subject string }
	oldByKS := make(map[kindSubject][]int)
	for i, g := range oldGrants {
		if !matchedOld[i] {
			ks := kindSubject{g.Kind, g.Subject}
			oldByKS[ks] = append(oldByKS[ks], i)
		}
	}
	for j, newG := range newGrants {
		if matchedNew[j] {
			continue
		}
		ks := kindSubject{newG.Kind, newG.Subject}
		if queue := oldByKS[ks]; len(queue) > 0 {
			i := queue[0]
			oldByKS[ks] = queue[1:]
			matchedOld[i] = true
			matchedNew[j] = true
			recordChanged(i, j)
		}
	}

	// Pass 3: match remaining storage grants on the same mount (e.g. fixed
	// storage migrating to a path variable at the same mount).
	oldByMount := make(map[string]int)
	for i, g := range oldGrants {
		if !matchedOld[i] && g.Kind == GrantStorage {
			if m, ok := grantFieldVal(g, "mount"); ok {
				oldByMount[m] = i
			}
		}
	}
	for j, newG := range newGrants {
		if matchedNew[j] || newG.Kind != GrantStorage {
			continue
		}
		if m, ok := grantFieldVal(newG, "mount"); ok {
			if i, found := oldByMount[m]; found && !matchedOld[i] {
				matchedOld[i] = true
				matchedNew[j] = true
				oldMode, _ := grantFieldVal(oldGrants[i], "mode")
				newMode, _ := grantFieldVal(newG, "mode")
				// An equivalent storage-to-path-variable migration asks for
				// nothing new and drops nothing.
				if !needSet[newG.Key] && oldMode == newMode {
					continue
				}
				recordChanged(i, j)
			}
		}
	}

	out := []StackGrantChange{}
	for j, newG := range newGrants {
		if ch := changeByNew[j]; ch != nil {
			out = append(out, *ch)
		} else if !matchedNew[j] {
			out = append(out, StackGrantChange{
				Change:          GrantChangeAdded,
				Key:             newG.Key,
				Kind:            StackGrantKind(newG.Kind),
				Subject:         newG.Subject,
				Fields:          unchangedFieldChanges(newG.Fields),
				Reason:          newG.Reason,
				MayFail:         newG.MayFail(),
				RequiresRestart: newG.RequiresRestart(),
				NeedsApproval:   needSet[newG.Key],
			})
		}
	}
	for i, oldG := range oldGrants {
		if !matchedOld[i] {
			out = append(out, StackGrantChange{
				Change:          GrantChangeRemoved,
				Key:             oldG.Key,
				Kind:            StackGrantKind(oldG.Kind),
				Subject:         oldG.Subject,
				Fields:          unchangedFieldChanges(oldG.Fields),
				Reason:          oldG.Reason,
				MayFail:         oldG.MayFail(),
				RequiresRestart: oldG.RequiresRestart(),
			})
		}
	}
	return out
}
