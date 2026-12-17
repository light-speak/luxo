package queue

import (
	"math"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

type deliveryIdentity struct {
	sequence  uint64
	timestamp int64
}

type natsDelivery struct {
	identity deliveryIdentity
	count    uint64
}

func deliveryCount(msg jetstream.Msg) uint64 {
	if held, ok := msg.(*renewedMessage); ok {
		return held.count
	}
	delivery, _ := readNATSDelivery(msg.Reply())
	return delivery.count
}

// readNATSDelivery reads the attempt count and stable message identity.
// nats.go's Metadata builds a token slice and a complete metadata object on
// every call. Keep the same v1 (9 tokens) and v2 (11+ tokens) layouts,
// including optional v2 suffixes.
func readNATSDelivery(reply string) (natsDelivery, error) {
	const prefix = "$JS.ACK."
	rest, ok := strings.CutPrefix(reply, prefix)
	if !ok {
		return natsDelivery{}, jetstream.ErrNotJSMessage
	}
	// The latest field we use is the v2 timestamp at index seven.
	// The pending count always follows it, even without a v2 suffix.
	var fields [8]string
	count := 0
	for {
		end := strings.IndexByte(rest, '.')
		if end == 0 || len(rest) == 0 {
			return natsDelivery{}, jetstream.ErrNotJSMessage
		}
		if end < 0 {
			count++
			break
		}
		if count < len(fields) {
			fields[count] = rest[:end]
		}
		count++
		rest = rest[end+1:]
	}
	index := 2 // v1: stream, consumer, delivered, streamSeq, consumerSeq, time, pending.
	if count != 7 {
		if count < 9 {
			return natsDelivery{}, jetstream.ErrNotJSMessage
		}
		index = 4 // v2 prepends domain and account hash.
	}
	delivered, ok := ackUnsigned(fields[index])
	if !ok || delivered == 0 {
		return natsDelivery{}, jetstream.ErrNotJSMessage
	}
	seq, ok := ackUnsigned(fields[index+1])
	if !ok || seq == 0 {
		return natsDelivery{}, jetstream.ErrNotJSMessage
	}
	timestamp, ok := ackTimestamp(fields[index+3])
	if !ok {
		return natsDelivery{}, jetstream.ErrNotJSMessage
	}
	return natsDelivery{identity: deliveryIdentity{seq, timestamp}, count: delivered}, nil
}

// ACK tokens are nonempty. Up to 19 digits always fit in an unsigned word.
func ackUnsigned(text string) (uint64, bool) {
	if len(text) > 19 {
		n, err := strconv.ParseUint(text, 10, 64)
		return n, err == nil
	}
	var n uint64
	for i := 0; i < len(text); i++ {
		digit := text[i] - '0'
		if digit > 9 {
			return 0, false
		}
		n = n*10 + uint64(digit)
	}
	return n, true
}

func ackTimestamp(text string) (int64, bool) {
	if text[0] == '-' || text[0] == '+' {
		ts, err := strconv.ParseInt(text, 10, 64)
		return ts, err == nil
	}
	n, ok := ackUnsigned(text)
	return int64(n), ok && n <= math.MaxInt64
}
