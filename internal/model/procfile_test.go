package model

import (
	"slices"
	"testing"
)

func TestReadProcfile(t *testing.T) {
	got := ReadProcfile("# how it runs\r\nweb: gunicorn app:app --bind 0.0.0.0:$PORT\r\n\nworker : celery -A app worker\nrelease:\n#release: no\nnothing\n  release: python manage.py migrate  ")
	want := []ProcfileLine{{"web", "gunicorn app:app --bind 0.0.0.0:$PORT"}, {"worker", "celery -A app worker"}, {"release", "python manage.py migrate"}}
	if !slices.Equal(got, want) {
		t.Errorf("ReadProcfile = %q, want %q", got, want)
	}
}
