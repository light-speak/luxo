package codegen

import "testing"

func TestGeneratedAsyncNullableModelChannelCapture(t *testing.T) {
	runGeneratedFixture(t, `
model Item @noTime { id: Int @id }

fn captureParam(input: Channel<Item>?, observed: Channel<Int>) {
  async {
    var id = 0
    if input != null {
      val item = <-input
      id = item.id
    }
    observed <- id
  }
}

fn captureTransaction(input: Channel<Item>?, observed: Channel<Int>) {
  val selected = transaction { return input }
  async {
    var id = 0
    if selected != null {
      val item = <-selected
      id = item.id
    }
    observed <- id
  }
}
`, asyncNullableChannelAssertions, StableIDs{
		ModelFields: map[string]map[string]int{"Item": {"id": 1}},
	})
}

const asyncNullableChannelAssertions = `package generated

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/pg"
)

func checkNullableChannelCapture(t *testing.T, start func(context.Context, chan *Item, chan int64) error) {
	t.Helper()
	for _, sample := range []struct {
		name string
		input chan *Item
		want int64
	}{
		{"live", make(chan *Item, 1), 42},
		{"null", nil, 0},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if sample.input != nil {
				sample.input <- &Item{Id: 42}
			}
			observed := make(chan int64, 1)
			if err := start(ctx, sample.input, observed); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-observed:
				if got != sample.want {
					t.Fatalf("observed %d, want %d", got, sample.want)
				}
			case <-ctx.Done():
				t.Fatal("async task did not use the captured channel")
			}
			if len(sample.input) != 0 {
				t.Fatal("async task did not consume the original channel")
			}
		})
	}
}

func TestCaptureNullableParameter(t *testing.T) {
	checkNullableChannelCapture(t, (&App{}).captureParam)
}

func TestCaptureNullableTransactionResult(t *testing.T) {
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	db, err := pg.NewDB(t.Context(), connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	checkNullableChannelCapture(t, NewFromDB(db).captureTransaction)
}
`
