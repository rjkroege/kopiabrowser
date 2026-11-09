package main

import (
	"fmt"
	"io"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
)

func printReport(w io.Writer, r *Report) {
	fmt.Fprintf(w, "domain %s\n", r.Domain)

	if r.Mount != "" {
		fmt.Fprintf(w, "mount  %s\n", r.Mount)
	}

	fmt.Fprintf(w, "db     %s (cloned %s)\n", r.Database, r.Taken.Format(time.RFC3339))

	for _, warn := range r.Warnings {
		fmt.Fprintf(w, "! %s\n", warn)
	}

	printBacklog(w, r)

	if r.Checks != nil {
		fmt.Fprintln(w, "\nconsistency (store / FP_snapshot / FS_snapshot / disk)")

		for _, c := range r.Checks {
			switch {
			case c.Skipped != "":
				fmt.Fprintf(w, "  %-19s  -  skipped: %s\n", c.Name, c.Skipped)
			case c.Info:
				fmt.Fprintf(w, "  %-19s %3d  (info) %s\n", c.Name, c.Count, c.Desc)
			default:
				fmt.Fprintf(w, "  %-19s %3d  %s\n", c.Name, c.Count, c.Desc)
			}

			for _, e := range c.Examples {
				fmt.Fprintf(w, "        %s\n", e)
			}

			if c.Count > len(c.Examples) {
				fmt.Fprintf(w, "        … %d more\n", c.Count-len(c.Examples))
			}
		}
	}

	if c := r.Census; c != nil {
		mark := "ok"
		if !c.OK() {
			mark = "MISMATCH"
		}

		fmt.Fprintf(w, "\ncensus %s: database root row dataless %d, materialized files %d; walk dataless %d, materialized files %d\n",
			mark, c.DBDataless, c.DBMaterialized, c.WalkDataless, c.WalkMaterialized)
		fmt.Fprintf(w, "  walk %s\n", c.WalkLine)

		if r.Ignored > 0 {
			fmt.Fprintf(w, "  (%d .DS_Store files left out: fileproviderd doesn't reconcile them)\n", r.Ignored)
		}
	}

	fmt.Fprintf(w, "\n(%s)\n", r.Elapsed)
}

func printBacklog(w io.Writer, r *Report) {
	b := r.Backlog
	l := b.LocalToExtension

	fmt.Fprintf(w, "\nbacklog %d of %d rows (at rest %d)\n", b.Pending(), b.Rows, b.AtRest)
	fmt.Fprintf(w, "  local → extension   %6d  (waiting on parent %d, scheduled %d, deleting %d, other %d)\n",
		l.Total, l.WaitingOnParent, l.Scheduled, l.Deleting, l.Rest)
	fmt.Fprintf(w, "  extension → disk    %6d\n", b.ExtensionToDisk)

	if b.Other > 0 {
		fmt.Fprintf(w, "  unclassified        %6d  (not at rest, in no bucket: not decoded by 080)\n", b.Other)
	}

	store := ""
	if r.StoreDirty >= 0 {
		store = fmt.Sprintf("  (store: %d dirty)", r.StoreDirty)
	}

	fmt.Fprintf(w, "  ours, not committed %6d%s\n", b.NotCommitted, store)
	fmt.Fprintf(w, "  retrying            %6d\n", len(b.Retrying))

	for _, t := range b.Retrying {
		next := ""
		if t.NextRetryNs > 0 {
			next = ", next " + time.Unix(0, t.NextRetryNs).Format("15:04:05")
		}

		fmt.Fprintf(w, "        %s %s job %d state %d, retry %d, error %s (%s)%s\n",
			t.Side, t.ItemID, t.JobType, t.State, t.RetryCount, orDash(t.Error), dweName(t.DomainWideError), next)
	}

	if len(b.AnchorExpired) > 0 {
		fmt.Fprintf(w, "  ANCHOR EXPIRED      %6d  FP_item_jobs type 5 with condition bit 21 (see prompts/144)\n", len(b.AnchorExpired))

		for _, j := range b.AnchorExpired {
			fmt.Fprintf(w, "        %s state %d reason %d\n", short(j.ItemID), j.State, j.Reason)
		}
	}

	fmt.Fprintf(w, "  shown, not counted: parked %d, delete holds %d, jobs %d (FS item %d, FP item %d), background downloads %d, tombstones FS %d / FP %d\n",
		b.Parked, b.Held, b.Jobs, b.FSItemJobs, b.FPItemJobs, b.BackgroundDLs, b.TombstonesFS, b.TombstonesFP)
}

func dweName(v int64) string {
	switch v {
	case 1:
		return "domain-wide"
	case 2:
		return "delete hold"
	case 4:
		return "per item"
	default:
		return fmt.Sprintf("domain_wide_error %d", v)
	}
}

func short(id string) string {
	switch id {
	case fpdb.RootID:
		return "root"
	case fpdb.TrashID:
		return "trash"
	}

	return id
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}
