package hr

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSearch(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth/token" {
			_, _ = w.Write([]byte(`{"access_token":"svc","expires_in":900,"token_type":"Bearer"}`))
			return
		}
		if r.URL.Path != "/api/v1/people-directory" || r.Header.Get("Authorization") != "Bearer svc" || r.URL.Query().Get("q") != "ann & co" {
			t.Errorf("asked HR %s with %q", r.URL, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"items":[{"employee_no":"E-1","first_name":"Ann ","last_name":"Akello","job_title":"Engineer","department_code":"EST"},{"employee_no":"","first_name":"X"}]}`))
	}))
	defer srv.Close()
	d := New(srv.URL+"/", srv.URL+"/oauth/token", "id", "secret")
	got, err := d.Search(context.Background(), " ann & co ")
	if err != nil || len(got) != 1 || got[0] != (Person{EmployeeNo: "E-1", Name: "Ann Akello", JobTitle: "Engineer", Department: "EST"}) {
		t.Fatalf("%+v %v", got, err)
	}
	status = http.StatusForbidden
	if _, err := d.Search(context.Background(), "ann & co"); err == nil {
		t.Fatal("a refusal read as an empty list")
	}
}

func TestNotConnected(t *testing.T) {
	for _, d := range []*Directory{New("", "t", "id", "s"), New("http://hr", "t", "id", ""), New("http://hr", "", "id", "s")} {
		if _, err := d.Search(context.Background(), ""); !errors.Is(err, ErrNotConnected) {
			t.Fatalf("err = %v", err)
		}
	}
}
