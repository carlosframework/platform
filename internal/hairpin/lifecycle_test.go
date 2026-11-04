package hairpin

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestHairpinAdmissionLifecycle(t *testing.T) {
	for _, fail := range []string{"", "install", "verify", "addresses-on", "exempt-on", "save-on"} {
		t.Run(fail, func(t *testing.T) {
			var calls []string
			op := func(name string) error {
				calls = append(calls, name)
				if name == fail {
					return errors.New(name)
				}
				return nil
			}
			fence, addresses, exempt := false, false, false
			ops := Operations{
				Install: func(context.Context) error {
					err := op("install")
					if err == nil {
						fence = true
					}
					return err
				},
				Verify: func(context.Context) error {
					if !fence {
						return errors.New("absent")
					}
					return op("verify")
				},
				Addresses: func(_ context.Context, on bool) error {
					n := "addresses-off"
					if on {
						n = "addresses-on"
						if !fence {
							t.Fatal("address without fence")
						}
					}
					err := op(n)
					if err == nil {
						addresses = on
					}
					return err
				},
				Exempt: func(_ context.Context, on bool) error {
					n := "exempt-off"
					if on {
						n = "exempt-on"
						if !fence {
							t.Fatal("exemption without fence")
						}
					}
					err := op(n)
					if err == nil {
						exempt = on
					}
					return err
				},
				Save: func(on bool) error {
					n := "save-off"
					if on {
						n = "save-on"
					}
					return op(n)
				},
			}
			err := ops.Enable(context.Background())
			if fail == "" {
				if err != nil || !addresses || !exempt {
					t.Fatalf("activation: %v %v", err, calls)
				}
				if !reflect.DeepEqual(calls, []string{"install", "verify", "addresses-on", "exempt-on", "save-on"}) {
					t.Fatal(calls)
				}
				calls = nil
				if err := ops.Disable(context.Background()); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(calls, []string{"save-off", "addresses-off", "exempt-off"}) {
					t.Fatal(calls)
				}
			} else if err == nil || addresses || exempt {
				t.Fatalf("rollback: %v %v addresses=%v exempt=%v", err, calls, addresses, exempt)
			}
		})
	}
	t.Run("failed-removal-keeps-fence-and-restores-deny", func(t *testing.T) {
		var calls []string
		ops := Operations{Save: func(bool) error { calls = append(calls, "save"); return nil }, Addresses: func(context.Context, bool) error { calls = append(calls, "remove"); return errors.New("ip") }, Exempt: func(context.Context, bool) error { calls = append(calls, "deny"); return nil }}
		if ops.Disable(context.Background()) == nil || !reflect.DeepEqual(calls, []string{"save", "remove", "deny"}) {
			t.Fatal(calls)
		}
	})
}
