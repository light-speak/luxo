package main

import "testing"

func TestRequestLogAccounting(t *testing.T) {
	client := []byte(`{"Mode":"h2c; request logs=sampled;","Warmup":{"Success":150},"Measurement":{"Success":150}}`)
	server := []byte(`{"Mode":"sampled","Delivered":2,"Bytes":200,"Dropped":1}`)
	if err := validateLogAccounting(client, server, "sampled"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{}`, `invalid`,
		`{"Mode":"sampled","Delivered":2,"Bytes":200}`,
		`{"Mode":"sampled","Delivered":2,"Bytes":200,"Dropped":1,"Failures":1}`,
	} {
		if err := validateLogAccounting(client, []byte(bad), "sampled"); err == nil {
			t.Fatal("accepted missing or inconsistent delivery", bad)
		}
	}
	for _, bad := range []string{
		`{}`, `invalid`,
		`{"Mode":"request logs=sampled;","Warmup":{"Failures":1}}`,
		`{"Mode":"request logs=sampled;","Warmup":{"Success":18446744073709551615},"Measurement":{"Success":1}}`,
	} {
		if err := validateLogAccounting([]byte(bad), server, "sampled"); err == nil {
			t.Fatal("accepted invalid workload", bad)
		}
	}
}
