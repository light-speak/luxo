package api

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Lists and parsed decimals need GC-visible storage. Only requests with
// these values allocate the table. A slot holds a typed column index.
type binaryCollections struct {
	ints      *binaryColumn[[]int64]
	durations *binaryColumn[[]time.Duration]
	floats    *binaryColumn[[]float64]
	times     *binaryColumn[[]time.Time]
	texts     *binaryColumn[[]string]
	decimals  *binaryColumn[[]decimal.Decimal]
	flags     *binaryColumn[[]bool]
	uuids     *binaryColumn[[]uuid.UUID]
	blobs     *binaryColumn[[][]byte]
	documents *binaryColumn[[]json.RawMessage]
	messages  *binaryColumn[BinaryMessages]
	decimal   *binaryColumn[decimal.Decimal]
	wide      *binaryColumn[[]byte]
	used      bool
}

func (c *binaryCollections) reset() {
	if !c.used {
		return
	}
	c.used = false
	c.ints.reset()
	c.durations.reset()
	c.floats.reset()
	c.times.reset()
	c.texts.reset()
	c.decimals.reset()
	c.flags.reset()
	c.uuids.reset()
	c.blobs.reset()
	c.documents.reset()
	c.messages.reset()
	c.decimal.reset()
	c.wide.reset()
}

func (c *binaryColumn[T]) reset() {
	if c != nil {
		*c = binaryColumn[T]{}
	}
}

func ensureColumn[T collectionValue](c **binaryColumn[T]) *binaryColumn[T] {
	if *c == nil {
		*c = new(binaryColumn[T])
	}
	return *c
}

func (r *Request) collectionStorage() *binaryCollections {
	if r.collections == nil {
		r.collections = new(binaryCollections)
	}
	r.collections.used = true
	return r.collections
}

type collectionValue interface {
	[]int64 | []time.Duration | []float64 | []time.Time | []string | []decimal.Decimal |
		[]bool | []uuid.UUID | [][]byte | []json.RawMessage | BinaryMessages | decimal.Decimal | []byte
}

// The first value sits in its column. Extra descriptors are
// only necessary for repeated types. Never reuse arrays owned by a caller.
type binaryColumn[T collectionValue] struct {
	first T
	rest  []T
}

func (c *binaryColumn[T]) add(v T) uint64 {
	if c.rest == nil {
		c.first = v
		c.rest = []T{} // Non-nil distinguishes an occupied column, including empty lists.
		return 0
	}
	c.rest = append(c.rest, v)
	return uint64(len(c.rest))
}

func (c *binaryColumn[T]) store(v T, end int, err error) (uint64, int, error) {
	if err != nil {
		return 0, 0, err
	}
	return c.add(v), end, nil
}

func (c *binaryColumn[T]) get(index uint64) T {
	if index == 0 {
		return c.first
	}
	return c.rest[index-1]
}

func readColumn[T collectionValue](r *Request, name string, kind paramKind, c *binaryColumn[T]) (T, error) {
	index := r.paramIndex(name)
	if index >= 0 {
		if slot := r.native(index); slot.kind == kind {
			return c.get(slot.word), nil
		}
	}
	return readParamObject[T](r, index, name)
}

// Only requested by the dynamic stream adapter.
func (c *binaryCollections) value(slot binarySlot) any {
	switch slot.kind {
	case paramInts:
		return c.ints.get(slot.word)
	case paramDurations:
		return c.durations.get(slot.word)
	case paramFloats:
		return c.floats.get(slot.word)
	case paramTimes:
		return c.times.get(slot.word)
	case paramStrings:
		return c.texts.get(slot.word)
	case paramDecimals:
		return c.decimals.get(slot.word)
	case paramBools:
		return c.flags.get(slot.word)
	case paramUUIDs:
		return c.uuids.get(slot.word)
	case paramBlobs:
		return c.blobs.get(slot.word)
	case paramDocuments:
		return c.documents.get(slot.word)
	case paramMessages:
		return c.messages.get(slot.word)
	case paramDecimal:
		return c.decimal.get(slot.word)
	}
	return nil
}
