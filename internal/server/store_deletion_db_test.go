package server

import "testing"

func TestDeleteRetiresCrashedDeployment(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"service", "project"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			store := newTestStore(t)
			ctx := t.Context()
			f := newDeletionFixture(t, store, StatusCrashed)
			// A crashed deployment still counts against its node until deletion.
			var err error
			if target == "service" {
				err = store.SoftDeleteService(ctx, f.service.ID)
			} else {
				err = store.SoftDeleteProject(ctx, f.project.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.GetDeployment(ctx, f.deployment.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != StatusRemoved {
				t.Errorf("deployment status after deleting %s = %q, want %q", target, got.Status, StatusRemoved)
			}
		})
	}
}

type deletionFixture struct {
	owner      *User
	project    Project
	service    Service
	deployment Deployment
}

func newDeletionFixture(t *testing.T, store *Store, status DeploymentStatus) deletionFixture {
	t.Helper()
	ctx := t.Context()
	user, workspace, err := store.CreateOwner(ctx, "owner@example.com", "Owner", "unused-password-hash")
	if err != nil {
		t.Fatalf("create owner and workspace: %v", err)
	}
	project, environment, err := store.CreateProject(ctx, workspace.ID, "Test Project", "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	service, err := store.CreateService(ctx, NewService{
		ProjectID: project.ID,
		Name:      "Test Database",
		Kind:      "database",
		Template:  "postgres",
	})
	if err != nil {
		t.Fatalf("create database service: %v", err)
	}
	node, err := store.CreateNode(ctx, "test-node", []byte("unused-node-token-hash"), true)
	if err != nil {
		t.Fatalf("create node: %v", err)
	}
	deployment := Deployment{
		ServiceID:     service.ID,
		EnvironmentID: environment.ID,
		NodeID:        &node.ID,
		Trigger:       "manual",
	}
	if err := store.CreateDeployment(ctx, &deployment); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	if err := store.SetDeploymentStatus(ctx, deployment.ID, status, ""); err != nil {
		t.Fatalf("set deployment status to %q: %v", status, err)
	}
	deployment, err = store.GetDeployment(ctx, deployment.ID)
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	if deployment.Status != status || deployment.NodeID == nil || *deployment.NodeID != node.ID {
		t.Fatalf("expected a %s deployment on node %s, got status %s on %v", status, node.ID, deployment.Status, deployment.NodeID)
	}
	return deletionFixture{user, project, service, deployment}
}
