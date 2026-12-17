package queue

import (
	"strconv"
	"strings"
	"testing"
)

func TestNATSDeliveryCount(t *testing.T) {
	for _, test := range []struct {
		subject string
		want    uint64
	}{
		{"$JS.ACK.stream.consumer.1.2.3.123456789.0", 1},
		{"$JS.ACK.domain.account.stream.consumer.100.2.3.123456789.0.token", 100},
		{"$JS.ACK._.account.stream.consumer.42.2.3.123456789.0", 42},
		{"$JS.ACK._.account.stream.consumer.42.2.3.123456789.0.token.extra", 42},
		{"$JS.ACK.stream.consumer.18446744073709551615.2.3.123456789.0", ^uint64(0)},
	} {
		got, err := readNATSDelivery(test.subject)
		if err != nil || got.count != test.want || got.identity != (deliveryIdentity{sequence: 2, timestamp: 123456789}) {
			t.Fatal(test.subject, got, err)
		}
	}
	for _, subject := range []string{
		"$JS.ACK.stream.consumer.1.2.3.123456789.", "$JS.ACK._.account.stream.consumer.42.2.3.123456789.0.",
		"$JS.ACK._.account.stream.consumer.42.2.3.123456789..token", "$JS.ACK._.account.stream.consumer.42.2.3.123456789.0.token..extra",
		"", "$JS.ACK.stream.consumer.1", "$XX.ACK.stream.consumer.1.2.3.123456789.0",
		"$JS.BAD.stream.consumer.1.2.3.123456789.0", "$JS.ACK.stream.consumer.1.2.3.123456789.0.extra",
		"$JS.ACK.stream.consumer.0.2.3.123456789.0", "$JS.ACK.stream.consumer..2.3.123456789.0",
		"$JS.ACK.stream.consumer.-1.2.3.123456789.0", "$JS.ACK.stream.consumer.+1.2.3.123456789.0",
		"$JS.ACK.stream.consumer.1a.2.3.123456789.0", "$JS.ACK.stream.consumer.18446744073709551616.2.3.123456789.0",
		"$JS.ACK.stream.consumer.1.0.3.123456789.0", "$JS.ACK.stream.consumer.1.18446744073709551616.3.123456789.0",
		"$JS.ACK.stream.consumer.1.2.3.invalid.0", "$JS.ACK.stream.consumer.1.2.3.9223372036854775808.0",
	} {
		if value, err := readNATSDelivery(subject); err == nil || value != (natsDelivery{}) {
			t.Fatal("invalid delivery accepted", subject, value, err)
		}
	}
}

func TestNATSDeliveryIdentityLongSubject(t *testing.T) {
	const prefix = "$JS.ACK."
	const middle = ".consumer.1."
	for _, offset := range []int{255, 256} {
		reply := prefix + strings.Repeat("s", offset-len(prefix)-len(middle)) + middle + "2.3.123456789.0"
		delivery, err := readNATSDelivery(reply)
		if err != nil {
			t.Fatal(err)
		}
		if delivery.identity != (deliveryIdentity{sequence: 2, timestamp: 123456789}) || delivery.count != 1 {
			t.Fatalf("long reply at offset %d: %+v", offset, delivery)
		}
	}
}

func FuzzNATSDeliveryCount(f *testing.F) {
	for _, value := range []string{"1", "42", "18446744073709551615", "18446744073709551616", "-1", "", "1.2"} {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, text string) {
		want, err := strconv.ParseUint(text, 10, 64)
		valid := err == nil && want > 0
		for _, r := range text {
			valid = valid && r >= '0' && r <= '9'
		}
		for _, prefix := range []string{"$JS.ACK.stream.consumer.", "$JS.ACK._.account.stream.consumer."} {
			got, err := readNATSDelivery(prefix + text + ".2.3.123456789.0")
			// Dots may change the ACK layout, so test malformed token shapes
			// separately rather than treating them as a single delivery field.
			for _, r := range text {
				if r == '.' {
					return
				}
			}
			if valid {
				if err != nil || got.count != want {
					t.Fatal(text, got, want, err)
				}
			} else if err == nil {
				t.Fatal("invalid count accepted", text, got)
			}
		}
	})
}

func TestNATSDeliveryNumberBoundaries(t *testing.T) {
	const prefix = "$JS.ACK.stream.consumer.1."
	for _, tc := range []struct {
		seq, stamp string
		want       deliveryIdentity
	}{
		{"1", "0", deliveryIdentity{1, 0}},
		{"18446744073709551615", "9223372036854775807", deliveryIdentity{^uint64(0), 1<<63 - 1}},
		{"0000000000000000000002", "0000000000000000000007", deliveryIdentity{2, 7}},
		{"2", "-9223372036854775808", deliveryIdentity{2, -1 << 63}},
		{"2", "+1", deliveryIdentity{2, 1}},
		{"01", "9223372036854775808", deliveryIdentity{}},
		{"01", "-9223372036854775809", deliveryIdentity{}},
		{"0", "0", deliveryIdentity{}},
		{"9x0", "1", deliveryIdentity{}},
		{"18446744073709551616", "1", deliveryIdentity{}},
	} {
		got, err := readNATSDelivery(prefix + tc.seq + ".1." + tc.stamp + ".0")
		if (err == nil) != (tc.want.sequence != 0) || got.identity != tc.want {
			t.Fatalf("sequence %q timestamp %q: %+v %v", tc.seq, tc.stamp, got, err)
		}
	}
}
