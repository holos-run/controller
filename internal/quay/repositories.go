package quay

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Repository is the subset of a Quay repository the reconciler reads back.
type Repository struct {
	// Namespace is the owning organization (or user) name.
	Namespace string `json:"namespace"`
	// Name is the repository name within the namespace.
	Name string `json:"name"`
	// Description is the repository description.
	Description string `json:"description,omitempty"`
	// IsPublic reports whether the repository is world-readable. Quay returns
	// visibility as this boolean on GET rather than the public/private string
	// used on create.
	IsPublic bool `json:"is_public"`
}

// createRepositoryRequest is the POST /api/v1/repository body. repo_kind is
// always "image" for the container repositories this controller manages.
type createRepositoryRequest struct {
	Namespace   string `json:"namespace"`
	Repository  string `json:"repository"`
	Visibility  string `json:"visibility"`
	Description string `json:"description"`
	RepoKind    string `json:"repo_kind"`
}

// CreateRepository creates an image repository named repo in namespace ns with
// the given visibility ("public" or "private") and description via
// POST /api/v1/repository (repo_kind "image").
//
// An already-existing repository is returned as an *APIError reporting
// IsConflict; use CreateRepositoryIfNotExists to treat that as success.
func (c *Client) CreateRepository(ctx context.Context, ns, repo, visibility, description string) error {
	req := createRepositoryRequest{
		Namespace:   ns,
		Repository:  repo,
		Visibility:  visibility,
		Description: description,
		RepoKind:    "image",
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/repository", req, nil)
	return mapDuplicateToConflict(err)
}

// CreateRepositoryIfNotExists creates the repository and returns nil when it
// already exists, so the call is idempotent across reconciler re-runs and
// create races.
//
// Quay signals an existing repository inconsistently: sometimes 409, sometimes
// a 400 reading "Could not create repository". The first is mapped to a
// conflict by isDuplicateMessage; for any other non-2xx, the method confirms
// existence with a GET and treats a present repository as success, so a genuine
// create failure still surfaces while a benign already-exists does not.
func (c *Client) CreateRepositoryIfNotExists(ctx context.Context, ns, repo, visibility, description string) error {
	err := c.CreateRepository(ctx, ns, repo, visibility, description)
	if err == nil || IsConflict(err) {
		return nil
	}
	// The create failed for some other reason; if the repository nonetheless
	// already exists, the failure was a benign duplicate (a Quay 400 we did not
	// recognize, or a concurrent creator winning the race), so succeed. If the
	// existence check itself fails, return the original create error.
	if _, getErr := c.GetRepository(ctx, ns, repo); getErr == nil {
		return nil
	}
	return err
}

// GetRepository fetches the repository ns/repo via
// GET /api/v1/repository/{ns}/{repo}. A missing repository is returned as an
// *APIError reporting IsNotFound.
func (c *Client) GetRepository(ctx context.Context, ns, repo string) (*Repository, error) {
	out := &Repository{}
	if err := c.doJSON(ctx, http.MethodGet, repositoryPath(ns, repo), nil, out); err != nil {
		return nil, err
	}
	// Quay's GET response omits namespace/name; populate them from the request
	// so callers always have the full identity.
	if out.Namespace == "" {
		out.Namespace = ns
	}
	if out.Name == "" {
		out.Name = repo
	}
	return out, nil
}

// changeVisibilityRequest is the POST .../changevisibility body.
type changeVisibilityRequest struct {
	Visibility string `json:"visibility"`
}

// UpdateRepositoryVisibility sets the repository's visibility ("public" or
// "private") via POST /api/v1/repository/{ns}/{repo}/changevisibility.
func (c *Client) UpdateRepositoryVisibility(ctx context.Context, ns, repo, visibility string) error {
	req := changeVisibilityRequest{Visibility: visibility}
	return c.doJSON(ctx, http.MethodPost, repositoryPath(ns, repo)+"/changevisibility", req, nil)
}

// updateDescriptionRequest is the PUT /api/v1/repository/{ns}/{repo} body.
type updateDescriptionRequest struct {
	Description string `json:"description"`
}

// UpdateRepositoryDescription sets the repository's description via
// PUT /api/v1/repository/{ns}/{repo}.
func (c *Client) UpdateRepositoryDescription(ctx context.Context, ns, repo, description string) error {
	req := updateDescriptionRequest{Description: description}
	return c.doJSON(ctx, http.MethodPut, repositoryPath(ns, repo), req, nil)
}

// DeleteRepository deletes the repository ns/repo via
// DELETE /api/v1/repository/{ns}/{repo}. A missing repository is returned as an
// *APIError reporting IsNotFound; use DeleteRepositoryIfExists to treat that as
// success.
func (c *Client) DeleteRepository(ctx context.Context, ns, repo string) error {
	return c.doJSON(ctx, http.MethodDelete, repositoryPath(ns, repo), nil, nil)
}

// DeleteRepositoryIfExists deletes the repository and returns nil when it is
// already absent, so the call is idempotent.
func (c *Client) DeleteRepositoryIfExists(ctx context.Context, ns, repo string) error {
	return ignoreNotFound(c.DeleteRepository(ctx, ns, repo))
}

// listRepositoriesResponse is one page of GET /api/v1/repository. Quay sets
// NextPage to an opaque token while more repositories remain and omits it on
// the last page.
type listRepositoriesResponse struct {
	Repositories []Repository `json:"repositories"`
	NextPage     string       `json:"next_page,omitempty"`
}

// maxRepositoryPages bounds how many pages ListRepositories follows, so a
// server that keeps returning a next_page cannot hold a reconcile forever.
const maxRepositoryPages = 1000

// ListRepositories returns every repository in namespace ns via
// GET /api/v1/repository?namespace={ns}, following Quay's next_page token from
// the first page until Quay omits it. The caller must be able to see the
// namespace's private repositories (an organization administrator or a
// superuser) for the list to be complete.
func (c *Client) ListRepositories(ctx context.Context, ns string) ([]Repository, error) {
	var all []Repository
	nextPage := ""
	for page := 0; ; page++ {
		if page >= maxRepositoryPages {
			return nil, fmt.Errorf("quay %s: listing repositories in %q: more than %d pages", c.host(), ns, maxRepositoryPages)
		}
		q := url.Values{}
		q.Set("namespace", ns)
		if nextPage != "" {
			q.Set("next_page", nextPage)
		}
		out := &listRepositoriesResponse{}
		if err := c.doJSON(ctx, http.MethodGet, "/api/v1/repository?"+q.Encode(), nil, out); err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			if r.Namespace == "" {
				r.Namespace = ns
			}
			all = append(all, r)
		}
		if out.NextPage == "" || out.NextPage == nextPage {
			return all, nil
		}
		nextPage = out.NextPage
	}
}

// repositoryPath builds the /api/v1/repository/{ns}/{repo} path with each
// segment escaped.
func repositoryPath(ns, repo string) string {
	return "/api/v1/repository/" + url.PathEscape(ns) + "/" + url.PathEscape(repo)
}
