package local

import (
	"errors"
	"fmt"
)

// ErrNotFound means that the workspace has no such record.
var ErrNotFound = errors.New("not found")

// NotFoundError names the server or the user that the workspace does not have.
type NotFoundError struct{ Kind, Name string }

func (e *NotFoundError) Error() string { return fmt.Sprintf("%s %q not found", e.Kind, e.Name) }
func (e *NotFoundError) Unwrap() error { return ErrNotFound }

// Code names the cause for other programs.
func (e *NotFoundError) Code() string {
	if e.Kind == "user" {
		return "USER_NOT_FOUND"
	}
	return "SERVER_NOT_FOUND"
}

// named adds what was looked for to ErrNotFound.
func named(kind, name string, err error) error {
	if errors.Is(err, ErrNotFound) {
		return &NotFoundError{Kind: kind, Name: name}
	}
	return err
}
