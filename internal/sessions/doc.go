// Package sessions owns share sessions and their lifecycle.
//
// A share moves from CREATED through UPLOADING to ACTIVE, then to a terminal
// state such as CLOSED, REVOKED, EXPIRED, or DELETED. Incomplete uploads must
// never become active shares.
package sessions
