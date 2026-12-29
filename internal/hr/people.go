// Package hr reads HR's (iag-erp) staff list. HR is the only place people are
// enrolled; this service only picks from its list.
package hr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	platformserviceauth "github.com/alvor-technologies/iag-platform-go/serviceauth"
)

// ErrNotConnected means the address or the service login for HR is not set.
var ErrNotConnected = errors.New("HR's address is not set (UPSTREAM_ERP)")

// Person is one working member of staff, as HR lets other services see them.
type Person struct {
	EmployeeNo string `json:"employeeNo"`
	Name       string `json:"name"`
	JobTitle   string `json:"jobTitle,omitempty"`
	Department string `json:"department,omitempty"`
	// Email is empty unless HR shares one.
	Email string `json:"email,omitempty"`
}

// Directory searches HR's people directory with this service's own login, so
// contracts staff need no HR permission to pick a contract manager.
type Directory struct {
	base string
	auth *platformserviceauth.Client
	http *http.Client
}

// New returns nil when HR is not connected.
func New(baseURL, tokenURL, clientID, clientSecret string) *Directory {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" || tokenURL == "" || clientID == "" || clientSecret == "" {
		return nil
	}
	return &Directory{
		base: baseURL,
		auth: platformserviceauth.NewClient(platformserviceauth.Options{
			TokenURL: tokenURL, ClientID: clientID, ClientSecret: clientSecret, Audience: "iag.erp",
		}),
		http: &http.Client{Timeout: 8 * time.Second},
	}
}

// Search returns working staff whose name, number, job title or department
// matches q (the first people by name when q is empty).
func (d *Directory) Search(ctx context.Context, q string) ([]Person, error) {
	if d == nil {
		return nil, ErrNotConnected
	}
	v := url.Values{"limit": {"20"}}
	if q = strings.TrimSpace(q); q != "" {
		v.Set("q", q)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/api/v1/people-directory?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if err := d.auth.AuthorizeRequest(ctx, req); err != nil {
		return nil, fmt.Errorf("sign in to HR: %w", err)
	}
	res, err := d.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("HR answered %d", res.StatusCode)
	}
	var out struct {
		Items []struct {
			EmployeeNo string `json:"employee_no"`
			FirstName  string `json:"first_name"`
			LastName   string `json:"last_name"`
			JobTitle   string `json:"job_title"`
			Department string `json:"department_code"`
			Email      string `json:"email"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	people := make([]Person, 0, len(out.Items))
	for _, p := range out.Items {
		name := strings.TrimSpace(strings.TrimSpace(p.FirstName) + " " + strings.TrimSpace(p.LastName))
		if p.EmployeeNo == "" || name == "" {
			continue
		}
		people = append(people, Person{EmployeeNo: p.EmployeeNo, Name: name, JobTitle: p.JobTitle, Department: p.Department, Email: strings.TrimSpace(p.Email)})
	}
	return people, nil
}
