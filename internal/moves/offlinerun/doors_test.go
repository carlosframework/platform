package offlinerun

import "testing"

// A 2xx that names no state is not an offline view: another door answered
// (an older console's move door, reached by a wrong path, said this one).
// As a POST's answer it says nothing about the write; as a status read's it
// is refused for good.
func TestAnAnswerThatIsNoOfflineViewIsUnreadable(t *testing.T) {
	post := func(body string) Answer {
		return answerOf(Exchange{Status: 202, Body: []byte(body)}, true)
	}
	if got := post(`{"state":"","region":"uk"}`); got != (Answer{}) {
		t.Errorf("a 202 with an empty state = %+v, want the zero Answer", got)
	}
	if got := post(`{"id":"mv_a","new":true}`); got != (Answer{}) {
		t.Errorf("a 202 with no state = %+v, want the zero Answer", got)
	}
	if got, want := post(`{"id":"mv_a","state":"offline-staging","new":true}`), (Answer{Accepted: true, ID: "mv_a"}); got != want {
		t.Errorf("a 202 view = %+v, want %+v", got, want)
	}
	if class, _ := ClassifyStatus(Exchange{Status: 200, Body: []byte(`{}`)}, nil); class != StatusRefused {
		t.Errorf("a 200 with no state is class %d, want StatusRefused", class)
	}
}
