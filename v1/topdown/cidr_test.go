package topdown

import (
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/storage"
	inmem "github.com/open-policy-agent/opa/v1/storage/inmem/test"
)

func TestNetCIDRExpandCancellation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	compiler := compileModules([]string{
		`
		package test

		p if { net.cidr_expand("1.0.0.0/1") }  # generating 2**31 hosts will take a while...
		`,
	})

	store := inmem.New()
	txn := storage.NewTransactionOrDie(ctx, store)
	cancel := NewCancel()

	query := NewQuery(ast.MustParseBody("data.test.p")).
		WithCompiler(compiler).
		WithStore(store).
		WithTransaction(txn).
		WithCancel(cancel)

	go func() {
		time.Sleep(time.Millisecond * 50)
		cancel.Cancel()
	}()

	qrs, err := query.Run(ctx)

	if err == nil || err.(*Error).Code != CancelErr {
		t.Fatalf("Expected cancel error but got: %v (err: %v)", qrs, err)
	}
}

func TestEvalNetCIDRMergeKeepsAddressFamiliesSeparate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		note string
		in   []string
		want []string
	}{
		{"ipv6 prefix covering the ipv4-mapped block", []string{"10.0.0.0/8", "::/1"}, []string{"10.0.0.0/8", "::/1"}},
		{"ipv4 merges within its family", []string{"10.0.0.0/9", "::/1", "10.128.0.0/9"}, []string{"10.0.0.0/8", "::/1"}},
		{"ipv6 merges within its family", []string{"::/2", "4000::/2", "10.0.0.0/8"}, []string{"10.0.0.0/8", "::/1"}},
		{"both default routes", []string{"0.0.0.0/0", "::/0"}, []string{"0.0.0.0/0", "::/0"}},
		{"longest ipv6 prefix covering the ipv4-mapped block", []string{"::/80", "1.2.3.4/32"}, []string{"1.2.3.4/32", "::/80"}},
		{"ipv6 prefix not covering the ipv4-mapped block", []string{"::/81", "1.2.3.4/32"}, []string{"1.2.3.4/32", "::/81"}},
		{"ipv4-mapped literal merges with ipv4", []string{"::ffff:10.0.0.0/104", "11.0.0.0/8", "::/1"}, []string{"10.0.0.0/7", "::/1"}},
		{"ipv4-mapped block counts as ipv4", []string{"::ffff:0:0/96", "::/1"}, []string{"0.0.0.0/0", "::/1"}},
		{"ipv4 only", []string{"10.0.0.0/9", "10.128.0.0/9", "192.168.0.0/16"}, []string{"10.0.0.0/8", "192.168.0.0/16"}},
		{"ipv6 only", []string{"2001:db8::/33", "2001:db8:8000::/33"}, []string{"2001:db8::/32"}},
	}

	for _, tc := range tests {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reversed=%t", tc.note, reversed), func(t *testing.T) {
				t.Parallel()

				in := slices.Clone(tc.in)
				if reversed {
					slices.Reverse(in)
				}

				networks := make([]*net.IPNet, 0, len(in))
				for _, s := range in {
					_, network, err := net.ParseCIDR(s)
					if err != nil {
						t.Fatal(err)
					}
					networks = append(networks, network)
				}

				var got []string
				for _, network := range evalNetCIDRMerge(networks) {
					got = append(got, network.String())
				}
				slices.Sort(got)

				if !slices.Equal(got, tc.want) {
					t.Fatalf("merging %v: got %v, want %v", in, got, tc.want)
				}
			})
		}
	}
}
