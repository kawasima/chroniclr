// Package boundary holds no code: its test keeps the direct use of the
// names that open a file, read a directory or start a process, in every
// package Chroniclr imports, to the functions that bound them,
// internal/fsread for what the working tree holds and gitcmd and
// source.Exec for programs, and to functions that open only Chroniclr's
// own files. A package imported is classified before it is used.
package boundary
