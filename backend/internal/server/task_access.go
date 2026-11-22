// Request principal authority, new-work ownership, and task access policy shared by HTTP and MCP operations.

package server

import (
	"context"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/auth"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
)

type principalKind int

const (
	principalAnonymous principalKind = iota
	principalUser
	principalTask
)

// requestPrincipal separates human and delegated task authority. The auth-free
// local operator is a user. A task never inherits authority from an attached
// human context, and a request without either is anonymous.
type requestPrincipal struct {
	kind   principalKind
	user   *auth.User
	taskID ksid.ID
}

func requestPrincipalFromContext(ctx context.Context) requestPrincipal {
	if id, ok := taskMCPTaskID(ctx); ok {
		return requestPrincipal{kind: principalTask, taskID: id}
	}
	if u, ok := auth.UserFromContext(ctx); ok && u.ID != "" {
		return requestPrincipal{kind: principalUser, user: u}
	}
	return requestPrincipal{}
}

func (p requestPrincipal) role() auth.Role {
	if p.kind == principalUser {
		return p.user.Role
	}
	return ""
}

// requestOwnerID returns the account that owns work requested by ctx, or "" for
// unowned work.
//
// TODO: Record the auth-free local operator as the owner of its new work. The
// task-access phase of docs/PLAN_MULTI_USER.md owns persisting
// auth.LocalOperatorID and migrating existing unowned tasks; until then local
// work stays unowned, as before the local account store existed.
func requestOwnerID(ctx context.Context) string {
	if u, ok := auth.UserFromContext(ctx); ok && u.ID != auth.LocalOperatorID {
		return u.ID
	}
	return ""
}

// taskAccess identifies the user or task principal making a request. A task
// principal takes precedence over any human context.
type taskAccess struct {
	userID           string
	delegatingTaskID ksid.ID
}

func taskAccessFromContext(ctx context.Context) taskAccess {
	p := requestPrincipalFromContext(ctx)
	switch p.kind {
	case principalTask:
		return taskAccess{delegatingTaskID: p.taskID}
	case principalUser:
		return taskAccess{userID: p.user.ID}
	default:
		return taskAccess{}
	}
}

// canAccess permits ordinary task access. The local operator may access every
// task, a user their own and legacy unowned tasks, and a task principal its
// direct children. An anonymous request has no task access.
func (access taskAccess) canAccess(t *taskrun.Task) bool {
	return access.canAccessOwner(t.OwnerID, t.ParentTaskID)
}

func (access taskAccess) canAccessOwner(ownerID string, parentTaskID ksid.ID) bool {
	switch {
	case access.delegatingTaskID != 0:
		return parentTaskID == access.delegatingTaskID
	case access.userID == auth.LocalOperatorID:
		return true
	case access.userID != "":
		return ownerID == "" || ownerID == access.userID
	default:
		return false
	}
}

// canInspect permits stable-ID task detail. A task principal can inspect any
// task by its stable ID, while ordinary callers use the regular owner policy.
func (access taskAccess) canInspect(t *taskrun.Task) bool {
	return access.delegatingTaskID != 0 || access.canAccess(t)
}
