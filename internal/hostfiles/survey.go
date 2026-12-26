package hostfiles

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/status"
)

// The ways an HA restore changes a files tree (HA conversion and moves
// design §5.1): what the publisher skips or refuses, and what a manifest of
// files has no entry for. LossBeside and LossSecrets are not the walk's: the
// first is an entry the app keeps beside its files directory, which nothing
// publishes, the second one activator.UnsealableSecrets names.
const (
	LossTooLarge    = "too-large"
	LossLink        = "link"
	LossSpecial     = "special"
	LossUnreadable  = "unreadable"
	LossEmptyFolder = "empty-folder"
	LossBeside      = "beside"
	LossSecrets     = "secrets"     // an env or key file the sealed publish refuses
	LossName        = "name"        // not valid UTF-8: the manifest's JSON would change it
	LossPathLength  = "path-length" // past MaxPathBytes
)

// SurveyExamples is how many names a loss keeps, and surveyExampleBytes how
// long each may be, quoted.
const (
	SurveyExamples     = 3
	surveyBatch        = 1024 // names held of one listing
	surveyExampleBytes = 200
)

// Survey is what publishing a files tree and restoring it elsewhere would
// keep (Files and Bytes) and change (Losses, sorted by reason, empty when
// the restored tree would be the same). Folder permissions and file times
// are not kept either, and are not counted.
type Survey struct {
	Files, Bytes int64
	Losses       []status.HAFileLoss
}

// Lose counts one entry lost for reason, and keeps the SurveyExamples names
// that sort first, so the answer doesn't depend on the order of the walk.
func (s *Survey) Lose(reason, rel string) {
	i, ok := slices.BinarySearchFunc(s.Losses, reason, func(l status.HAFileLoss, r string) int { return strings.Compare(l.Reason, r) })
	if !ok {
		s.Losses = slices.Insert(s.Losses, i, status.HAFileLoss{Reason: reason})
	}
	l := &s.Losses[i]
	l.Count++
	q := surveyExample(rel)
	at, _ := slices.BinarySearch(l.Examples, q)
	l.Examples = slices.Insert(l.Examples, at, q)
	l.Examples = l.Examples[:min(len(l.Examples), SurveyExamples)]
}

// EachName calls each with every name in dir, in no order, a batch at a
// time, so a listing of any length holds only surveyBatch names. It stops at
// ctx's end or at each's first error.
func EachName(ctx context.Context, dir *os.File, each func(name string) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := dir.Readdirnames(surveyBatch)
		if errors.Is(err, io.EOF) {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := each(name); err != nil {
				return err
			}
		}
	}
}

// surveyExample quotes rel to printable ASCII, cut to surveyExampleBytes.
func surveyExample(rel string) string {
	q := strconv.QuoteToASCII(rel[:min(len(rel), surveyExampleBytes)])
	if len(q) <= surveyExampleBytes && len(rel) <= surveyExampleBytes {
		return q
	}
	return q[:min(len(q), surveyExampleBytes-3)] + "..."
}

// unstorable is why no manifest can hold an entry at rel, "" when one can.
func unstorable(rel string) string {
	switch {
	case withinTreeCap(rel) != nil:
		return LossPathLength
	case !utf8.ValidString(rel):
		return LossName
	}
	return ""
}
