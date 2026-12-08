package workgroups

import (
	"context"
	"strings"

	"github.com/xiant10/t10-modkit/groups"
)

// maxGroups bounds one answer: nobody is on more work groups than this.
const maxGroups = 1000

// GroupsOfMember is every work group the user, a person or an agent account, is an
// active member of now, for the module contract's groups feature: members a work group
// takes from its linked org unit count, and archived work groups don't. It answers IDs,
// names and roles, never a charter or an item.
func (s *Service) GroupsOfMember(ctx context.Context, tenantID, userID string) ([]groups.Group, error) {
	rows, err := s.pool.Query(ctx, `
SELECT g.id, g.name, m.role
FROM collab.work_group_members m
JOIN collab.work_groups g ON g.tenant_id = m.tenant_id AND g.id = m.work_group_id
WHERE m.tenant_id = $1 AND m.user_id = $2 AND g.archived_at IS NULL
ORDER BY g.name, g.id
LIMIT $3`, tenantID, userID, maxGroups)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []groups.Group{}
	for rows.Next() {
		var id, name, role string
		if err := rows.Scan(&id, &name, &role); err != nil {
			return nil, err
		}
		out = append(out, groups.Group{Ref: "collab:work_group:" + id, Name: name, Role: role})
	}
	return out, rows.Err()
}

// GroupsOfRecord is the work groups a record of collab's belongs to: a work group
// itself, or a work item on one. Anything else, a deleted item or an archived work
// group answers none.
func (s *Service) GroupsOfRecord(ctx context.Context, tenantID, ref string) ([]groups.Group, error) {
	parts := strings.Split(ref, ":")
	if len(parts) != 3 || parts[0] != "collab" || parts[2] == "" {
		return []groups.Group{}, nil
	}
	var query string
	switch parts[1] {
	case "work_group":
		query = `
SELECT g.id, g.name FROM collab.work_groups g
WHERE g.tenant_id = $1 AND g.id = $2 AND g.archived_at IS NULL`
	case "work_item":
		query = `
SELECT g.id, g.name
FROM collab.work_items i
JOIN collab.work_groups g ON g.tenant_id = i.tenant_id AND g.id = i.work_group_id
WHERE i.tenant_id = $1 AND i.id = $2 AND i.deleted_at IS NULL AND g.archived_at IS NULL`
	default:
		return []groups.Group{}, nil
	}
	rows, err := s.pool.Query(ctx, query, tenantID, parts[2])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []groups.Group{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out = append(out, groups.Group{Ref: "collab:work_group:" + id, Name: name})
	}
	return out, rows.Err()
}
