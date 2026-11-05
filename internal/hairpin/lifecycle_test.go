package hairpin

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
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
			var savedActive, savedClosed bool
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
				Save: func(on, closed bool) error {
					savedActive, savedClosed = on, closed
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
				if err := ops.Revoke(context.Background()); err != nil {
					t.Fatal(err)
				}
				if savedActive || !savedClosed {
					t.Fatal("disable did not tombstone")
				}
				if !reflect.DeepEqual(calls, []string{"save-off", "addresses-off", "exempt-off"}) {
					t.Fatal(calls)
				}
			} else if err == nil || addresses || exempt || savedActive || savedClosed {
				t.Fatalf("rollback: %v %v addresses=%v exempt=%v", err, calls, addresses, exempt)
			}
		})
	}
	t.Run("failed-removal-keeps-fence-and-restores-deny", func(t *testing.T) {
		var calls []string
		ops := Operations{Save: func(bool, bool) error { calls = append(calls, "save"); return nil }, Addresses: func(context.Context, bool) error { calls = append(calls, "remove"); return errors.New("ip") }, Exempt: func(context.Context, bool) error { calls = append(calls, "deny"); return nil }}
		if ops.Revoke(context.Background()) == nil || !reflect.DeepEqual(calls, []string{"save", "remove", "deny"}) {
			t.Fatal(calls)
		}
	})
}

func TestHairpinDeactivationDetached(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		for _, expired := range []bool{false, true} {
			t.Run(fmt.Sprintf("revoke=%v/expired=%v", revoke, expired), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				if expired {
					cancel()
					ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				}
				cancel()
				var calls []string
				cleanup := func(ctx context.Context, name string) error {
					deadline, ok := ctx.Deadline()
					if ctx.Err() != nil || !ok || time.Until(deadline) > 15*time.Second {
						t.Fatalf("cleanup context: %v %v", ctx.Err(), deadline)
					}
					calls = append(calls, name)
					return nil
				}
				ops := Operations{
					Save: func(active, closed bool) error {
						if active || closed != revoke {
							t.Fatal(active, closed)
						}
						return errors.New("save")
					},
					Addresses: func(ctx context.Context, on bool) error {
						if on {
							t.Fatal("add")
						}
						return cleanup(ctx, "remove")
					},
					Exempt: func(ctx context.Context, on bool) error {
						if on {
							t.Fatal("exempt")
						}
						return cleanup(ctx, "deny")
					},
				}
				var err error
				if revoke {
					err = ops.Revoke(ctx)
				} else {
					err = ops.Rollback(ctx)
				}
				if err == nil || !reflect.DeepEqual(calls, []string{"remove", "deny"}) {
					t.Fatal(err, calls)
				}
			})
		}
	}
}
