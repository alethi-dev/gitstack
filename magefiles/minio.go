//go:build mage

package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/pkg/errors"
)

// The local S3 for the storage core's S3 backend
// (internal/storage/objstore, docs/design/2026-10-17-cloud-storage.md,
// "Local first"): one MinIO container under the owner's Colima docker,
// shared by every worktree, next to `mage db`. The S3 tests make a bucket
// on it and give each test a key prefix of its own, so worktrees never
// see each other's files.
//
// MinIO no longer publishes images on Docker Hub (minio/minio is gone)
// and quay.io refuses anonymous pulls, so this is Bitnami's build of
// MinIO RELEASE.2025-04-22, from the bitnamilegacy archive. It starts the
// server with no arguments, which is also what lets CI run it as a
// service container. It holds test files only.
const (
	minioContainer = "gitstack-minio"
	minioVolume    = "gitstack-minio-data"
	minioImage     = "bitnamilegacy/minio:2025.4.22"
	minioUser      = "gitstack"
	minioPassword  = "gitstack-secret"
	// minioURL is the default of GITSTACK_TEST_S3_ENDPOINT. Keep it in
	// step with internal/storage/objstore's s3_test.go.
	minioURL = "http://127.0.0.1:9000"
)

// minioTarget dispatches `mage minio <sub>`.
func minioTarget(ctx context.Context) error {
	sub, _ := GetConfig(ctx).sub()
	switch sub {
	case "", "-h", "--help", "help":
		return helpFor("minio")
	case "up":
		return minioUp(ctx)
	case "down":
		return minioDown(ctx)
	case "reset":
		return minioReset(ctx)
	default:
		return unknownSub("minio", sub)
	}
}

// minioUp starts the container, creating it and its volume on first use,
// and waits until MinIO answers. Idempotent.
func minioUp(ctx context.Context) error {
	if err := dockerReachable(ctx); err != nil {
		return err
	}
	state, err := containerState(ctx, minioContainer)
	if err != nil {
		return err
	}
	switch state {
	case "running":
	case "":
		err = docker(ctx, "run", "--detach", "--name", minioContainer,
			"--publish", "127.0.0.1:9000:9000",
			"--volume", minioVolume+":/bitnami/minio/data",
			"--env", "MINIO_ROOT_USER="+minioUser,
			"--env", "MINIO_ROOT_PASSWORD="+minioPassword,
			minioImage)
	default:
		err = docker(ctx, "start", minioContainer)
	}
	if err != nil {
		return err
	}
	if err := waitForMinio(ctx); err != nil {
		return err
	}
	fmt.Printf("minio: %s is up (%s)\n  GITSTACK_TEST_S3_ENDPOINT default: %s (user %s)\n", minioContainer, minioImage, minioURL, minioUser)
	return nil
}

// minioDown stops and removes the container, keeping its volume.
func minioDown(ctx context.Context) error {
	if err := dockerReachable(ctx); err != nil {
		return err
	}
	state, err := containerState(ctx, minioContainer)
	if err != nil {
		return err
	}
	if state == "" {
		fmt.Printf("minio: %s is not running\n", minioContainer)
		return nil
	}
	if err := docker(ctx, "rm", "--force", minioContainer); err != nil {
		return err
	}
	fmt.Printf("minio: %s stopped (volume %s kept)\n", minioContainer, minioVolume)
	return nil
}

// minioReset removes the container and its volume, then starts a fresh
// one.
func minioReset(ctx context.Context) error {
	if err := minioDown(ctx); err != nil {
		return err
	}
	if out, err := dockerOutput(ctx, "volume", "ls", "--quiet", "--filter", "name=^"+minioVolume+"$"); err != nil {
		return err
	} else if out != "" {
		if err := docker(ctx, "volume", "rm", minioVolume); err != nil {
			return err
		}
	}
	return minioUp(ctx)
}

// waitForMinio polls MinIO's liveness endpoint. A first start initializes
// the data folder, which takes a few seconds.
func waitForMinio(ctx context.Context) error {
	deadline := time.Now().Add(60 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		resp, err := client.Get(minioURL + "/minio/health/live")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = errors.Errorf("status %s", resp.Status)
		}
		if time.Now().After(deadline) {
			return errors.Errorf("minio in %s not ready after 60s: %v (see `docker logs %s`)", minioContainer, err, minioContainer)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
