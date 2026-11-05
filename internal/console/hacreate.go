package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// haCreateShapeRefusal applies before seed dispatch as well as plain creates.
func (s *Server) haCreateShapeRefusal(rec provision.Record) *doorRefusal {
	if rec.Demo != nil {
		return demoDataRefusal()
	}
	if s.haCreate(rec.Region, rec.Pool) && rec.KindOrDefault() == "instance" && len(rec.AddrsOrDefault()) == 0 && rec.Runtime == "" && !rec.HibernateOrDefault() {
		return &doorRefusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf("%s has high availability turned on. binary socket instances must allow hibernation. resident rootfs instances are still allowed.", s.offlinePlace(rec.Region))}
	}
	return nil
}

// firstHALeftover requires one bounded whole-prefix LIST. It reads no bodies
// and returns only a fixed class, so private keys cannot reach the response.
// This proof reserves nothing; first wake must still prove an empty prefix.
func firstHALeftover(ctx context.Context, st release.Store, prefix string) (class string, err error) {
	pages, ok := st.(release.PageLister)
	if !ok {
		return "", errors.New("home data store has no bounded listing")
	}
	keys, err := pages.ListPage(ctx, prefix, "", 1)
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		return "", nil
	}
	if !strings.HasPrefix(keys[0], prefix) {
		return "", errors.New("home data listing returned a key outside the prefix")
	}
	key := strings.TrimPrefix(keys[0], prefix)
	switch {
	case key == "lock.json":
		return "lock", nil
	case strings.HasPrefix(key, "files/"):
		return "files", nil
	}
	for level := 0; level <= dbdoor.MaxLevel; level++ {
		if strings.HasPrefix(key, fmt.Sprintf("%04x/", level)) {
			return "replica", nil
		}
	}
	return "other", nil
}
