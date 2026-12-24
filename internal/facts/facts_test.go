package facts

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestWriter(t *testing.T) {
	var out []byte
	w := Writer{Put: func(ch byte) { out = append(out, ch) }}
	w.Open("", '{')
	w.Number("zero", 0)
	w.Number("ten", 10)
	w.Number("most", math.MaxUint64)
	w.Flag("on", true)
	w.Flag("off", false)
	w.Text("text", `a "b" \c`)
	w.Bytes("bytes", []byte("x\n\"\xff\x00</script>"))
	w.Open("said", '"')
	w.Put('y')
	w.Close('"')
	w.Open("none", '[')
	w.Close(']')
	w.Open("list", '[')
	for i := range 2 {
		w.Open("", '{')
		w.Number("i", uint64(i))
		w.Close('}')
	}
	w.Number("", 7)
	w.Close(']')
	w.Close('}')
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := map[string]any{
		"zero": 0.0, "ten": 10.0, "most": float64(math.MaxUint64), "on": true, "off": false,
		"text": `a "b" \c`, "bytes": `x?"??</script>`, "said": "y", "none": []any{},
		"list": []any{map[string]any{"i": 0.0}, map[string]any{"i": 1.0}, 7.0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v from %s", got, out)
	}
}
