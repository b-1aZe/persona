package readmodel

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// projectionNotListedYet are the Facts fields GET /api/v1/todos does not carry yet; a field the row starts carrying is
// reported here, to be copied in Facts and dropped from this set.
var projectionNotListedYet = map[string]bool{}

// Every field of a listed row, filled, reads the same through the adapter as through the row's JSON, and every JSON
// field of projection.Facts is one the row writes: a field added to either side without the other fails here, field
// by field.
func TestProjectionFactsMatchTheList(t *testing.T) {
	var row ListedTodo
	n := 0
	fillForTest(reflect.ValueOf(&row).Elem(), 0, &n)
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var decoded projection.Facts
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	got := Facts(row, nil, nil)
	ft, gv, dv := reflect.TypeOf(decoded), reflect.ValueOf(got), reflect.ValueOf(decoded)
	for i := range ft.NumField() {
		name, tag := ft.Field(i).Name, ft.Field(i).Tag.Get("json")
		if tag == "-" {
			continue
		}
		listed := !dv.Field(i).IsZero()
		switch {
		case projectionNotListedYet[name] && listed:
			t.Errorf("GET /api/v1/todos carries %s now: copy it in Facts and drop it from "+
				"projectionNotListedYet", name)
		case !projectionNotListedYet[name] && !listed:
			t.Errorf("projection.Facts.%s (%q) is not a field of the listed row", name, strings.Split(tag, ",")[0])
		case !reflect.DeepEqual(gv.Field(i).Interface(), dv.Field(i).Interface()):
			a, _ := json.Marshal(gv.Field(i).Interface())
			j, _ := json.Marshal(dv.Field(i).Interface())
			t.Errorf("projection.Facts.%s: the adapter gives %s, the row's JSON %s", name, a, j)
		}
	}
}

// fillForTest gives every JSON-serialized exported field v reaches a value that is not zero (one element for a slice
// or map), at most eight levels deep; n makes each time and number its own.
func fillForTest(v reflect.Value, depth int, n *int) {
	if depth > 8 {
		return
	}
	*n++
	switch {
	case v.Type() == reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC).Add(time.Duration(*n) * time.Minute)))
		return
	case v.Type() == reflect.TypeFor[json.RawMessage]():
		v.SetBytes([]byte(`{}`))
		return
	}
	if v.Kind() == reflect.Uint8 && v.Type().Implements(reflect.TypeFor[json.Marshaler]()) {
		v.SetUint(1) // a closed set of present, true and false: no other number has a JSON value
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("v" + strings.Repeat("x", *n%3+1))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(*n%100 + 1))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(*n%100 + 1))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fillForTest(p.Elem(), depth+1, n)
		v.Set(p)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fillForTest(s.Index(0), depth+1, n)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillForTest(k, depth+1, n)
		fillForTest(e, depth+1, n)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() && f.Tag.Get("json") != "-" {
				fillForTest(v.Field(i), depth+1, n)
			}
		}
	}
}

func TestProjectionWatchUsesCurrentParkAndLatestReview(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 123, time.UTC)
	current := &todobook.ParkWatchObservation{CheckedAt: at.Add(time.Minute), Result: proto.RoutineCheckResult{ExitCode: 1, Summary: "Current check", Matched: true}, Failure: &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: "offline"}, Failures: 2}
	row := ListedTodo{Todo: todobook.Todo{Supervision: &todobook.Supervision{State: todobook.ReviewParked,
		Parked:  &todobook.Parked{WatchStopped: true, Until: at.Add(time.Hour), Evidence: &todobook.ParkEvidence{Kind: "watch", Wake: "Build completes", Watch: &todobook.ParkWatch{Machine: "computer", Command: "check-build", Interval: 300, Timeout: 30, Trigger: "exit_code", Risk: "low"}}, WatchObservation: current},
		Reviews: []todobook.TaskReview{{At: at.Add(-time.Hour), Verdict: todobook.ReviewParked, WatchObservation: &todobook.ParkWatchObservation{Failure: &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: "stale"}}}, {At: at, Verdict: todobook.ReviewParked}},
	}}}
	facts := Facts(row, nil, time.UTC)
	wait := projection.Wait(facts, at.Add(time.Minute))
	if wait == nil {
		t.Fatal("missing parked wait")
	}
	watch := wait.Watch
	if watch == nil || !watch.Stopped || !watch.ParkAt.Equal(at) || watch.ExitCode != 0 || watch.IntervalS != 300 || watch.TimeoutS != 30 {
		t.Fatalf("watch identity/config lost: %+v", watch)
	}
	if watch.Observation == nil || watch.Observation.Failure == nil || watch.Observation.Failure.Message != "offline" || watch.Observation.Result.Summary != "Current check" || !watch.Observation.Result.Matched {
		t.Fatalf("current observation lost: %+v", watch.Observation)
	}
	current.Result.Summary = "Changed later"
	if watch.Observation.Result.Summary != "Current check" {
		t.Fatal("adapter retained mutable observation")
	}
}
