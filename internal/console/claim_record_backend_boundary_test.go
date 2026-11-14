package console

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
)

func TestEveryBackendMutationTraversesBoundary(t *testing.T) {
	calls := 0
	check := func(context.Context, hostops.MutationTarget) error { calls++; return hostops.ErrPending }
	provisioner, _ := NewStoreProvisionerBoundary(objstore.NewMemProvisioner("ie"), check)
	scanner, _ := NewScannerBoundary(objstore.NewMemScanner(), check)
	email, _ := NewMailProvisionerBoundary(mail.NewMemProvisioner("123456789012"), check)
	dns, _ := NewDNSWriterBoundary(dnsrec.NewMemWriter(), check)
	cases := []struct {
		value any
		iface reflect.Type
		read  []string
	}{
		{provisioner, reflect.TypeFor[objstore.Provisioner](), nil},
		{scanner, reflect.TypeFor[objstore.Scanner](), []string{"Capacity", "Enforcement", "Provenance", "Status", "Verdict"}},
		{email, reflect.TypeFor[mail.Provisioner](), []string{"IdentityStatus", "KeyState"}},
		{dns, reflect.TypeFor[dnsrec.Writer](), nil},
	}
	for _, c := range cases {
		rt := reflect.TypeOf(c.value).Elem()
		for i := 0; i < rt.NumField(); i++ {
			if rt.Field(i).Anonymous {
				t.Fatalf("%s promotes a raw interface", rt)
			}
		}
		for i := 0; i < c.iface.NumMethod(); i++ {
			m := c.iface.Method(i)
			if slices.Contains(c.read, m.Name) {
				continue
			}
			t.Run(c.iface.PkgPath()+"/"+c.iface.Name()+"/"+m.Name, func(t *testing.T) {
				f := reflect.ValueOf(c.value).MethodByName(m.Name)
				in := make([]reflect.Value, f.Type().NumIn())
				for j := range in {
					typ := f.Type().In(j)
					in[j] = reflect.Zero(typ)
					if typ == reflect.TypeFor[context.Context]() {
						in[j] = reflect.ValueOf(t.Context())
					}
					if typ.Kind() == reflect.String {
						in[j] = reflect.ValueOf("probe")
					}
				}
				before := calls
				out := f.Call(in)
				if calls != before+1 {
					t.Fatalf("method bypassed boundary: calls %d -> %d", before, calls)
				}
				err, ok := out[len(out)-1].Interface().(error)
				if !ok || !errors.Is(err, hostops.ErrPending) {
					t.Fatalf("refusal lost: %v", out)
				}
			})
		}
	}
}
