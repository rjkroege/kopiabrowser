package main

import "github.com/rjkroege/kopiabrowser/gokopiafp/fpcheck"

// The four-way report lives in gokopiafp/fpcheck, shared with cmd/fpaudit
// (prompts/151).
type (
	Check  = fpcheck.Check
	Inputs = fpcheck.Inputs
)

// Consistency is fpcheck.Consistency.
func Consistency(in Inputs) []Check { return fpcheck.Consistency(in) }

const (
	ckStoreNotFP = fpcheck.CkStoreNotFP
	ckFPNotStore = fpcheck.CkFPNotStore
	ckContent    = fpcheck.CkContent
	ckStructural = fpcheck.CkStructural
	ckDirVersion = fpcheck.CkDirVersion
	ckDiskSize   = fpcheck.CkDiskSize
	ckOwnerMode  = fpcheck.CkOwnerMode
	ckDataless   = fpcheck.CkDataless
	ckWalkNotFS  = fpcheck.CkWalkNotFS
	ckFSNotWalk  = fpcheck.CkFSNotWalk
)
