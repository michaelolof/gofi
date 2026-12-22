package rules

import (
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsIPv4(t *testing.T) {
	tests := []struct {
		name      string
		valParams ValidatorContext
		val       any
		wantErr   bool
	}{
		{
			name: "valid ipv4",
			valParams: ValidatorContext{
				Type: reflect.TypeOf(""),
				Kind: reflect.String,
			},
			val:     "192.168.1.1",
			wantErr: false,
		},
		{
			name: "invalid ipv4",
			valParams: ValidatorContext{
				Type: reflect.TypeOf(""),
				Kind: reflect.String,
			},
			val:     "256.256.256.256",
			wantErr: true,
		},
		{
			name: "ipv6 as ipv4",
			valParams: ValidatorContext{
				Type: reflect.TypeOf(""),
				Kind: reflect.String,
			},
			val:     "::1",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := IsIPv4(tt.valParams)
			err := validator(tt.val)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// tcp_addr and udp_addr accept an IPv4 or an IPv6 address with a port.
func TestTCPAndUDPAddr(t *testing.T) {
	for name, rule := range map[string]func(ValidatorContext) func(any) error{
		"tcp_addr": IsTCPAddrResolvable,
		"udp_addr": IsUDPAddrResolvable,
	} {
		validator := rule(ValidatorContext{Type: reflect.TypeOf(""), Kind: reflect.String})
		for _, val := range []string{"127.0.0.1:80", "[::1]:80"} {
			assert.NoError(t, validator(val), "%s(%q)", name, val)
		}
		for _, val := range []string{"", "not an address", "300.1.1.1:80"} {
			assert.Error(t, validator(val), "%s(%q)", name, val)
		}
	}
}

// hostname follows RFC 952: labels start with a letter and need no top-level
// domain.
func TestIsHostnameRFC952(t *testing.T) {
	validator := IsHostnameRFC952(ValidatorContext{Type: reflect.TypeOf(""), Kind: reflect.String})
	for _, val := range []string{"localhost", "a", "my-host", "api.example.com", "Host1.Example.COM"} {
		assert.NoError(t, validator(val), "%q", val)
	}
	for _, val := range []string{"", "1host", "-host", "host-", "host..com", "host.", "ho st", "host_1"} {
		assert.Error(t, validator(val), "%q", val)
	}
}

// cidrv4 and cidrv6 report a parse error for input that is not a CIDR.
func TestCIDRParseErrors(t *testing.T) {
	v4 := IsCIDRv4(ValidatorContext{Type: reflect.TypeOf(""), Kind: reflect.String})
	v6 := IsCIDRv6(ValidatorContext{Type: reflect.TypeOf(""), Kind: reflect.String})
	assert.NoError(t, v4("10.0.0.0/8"))
	assert.NoError(t, v6("2001:db8::/32"))
	for _, val := range []string{"", "garbage", "10.0.0.0/99"} {
		assert.Error(t, v4(val), "%q", val)
		assert.Error(t, v6(val), "%q", val)
	}
	assert.Error(t, v4("2001:db8::/32"))
	assert.Error(t, v6("10.0.0.0/8"))
}

// Rules built without a kind (reflect.Invalid) pick the kind of each value.
// Calls run in parallel must not share that choice, and a nil value fails
// without a panic.
func TestInvalidKindRulesConcurrent(t *testing.T) {
	build := map[string]func(ValidatorContext) func(any) error{
		"min": IsMin, "max": IsMax, "len": IsLen, "eq": IsEq,
		"ip": IsIP, "ipv4": IsIPv4, "ipv6": IsIPv6, "ip4_addr_syntax": IsIP4Addr, "ip6_addr_syntax": IsIP6Addr,
		"cidr": IsCIDR, "cidrv4": IsCIDRv4, "cidrv6": IsCIDRv6, "mac": IsMAC, "unix_addr": IsUnixAddrResolvable,
		"fqdn": IsFQDN, "hostname": IsHostnameRFC952, "hostname_port": IsHostnamePort, "hostname_rfc1123": IsHostnameRFC1123,
		"fileUrl": IsFileURL, "datauri": IsDataURI, "uri": IsURI, "url": IsURL, "http_url": IsHttpURL, "url_encoded": IsURLEncoded,
		"alpha": IsAlpha, "email": IsEmail, "cron": IsCron, "btc_addr_bech32": IsBTCAddressBech32,
		"datetime": IsDatetime, "timezone": IsTimezone, "boolean": IsBoolean,
	}
	values := []any{"192.168.0.1", 7, []int{1, 2}, map[string]int{"a": 1}, true, 3.5}
	for name, rule := range build {
		validator := rule(ValidatorContext{Kind: reflect.Invalid, Options: []any{"2"}})
		assert.NotPanics(t, func() { assert.Error(t, validator(nil), "%s(nil)", name) }, name)

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for _, val := range values {
					assert.NotPanics(t, func() { _ = validator(val) }, "%s(%v)", name, val)
				}
			}()
		}
		wg.Wait()
	}
}
