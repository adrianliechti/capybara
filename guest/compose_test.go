//go:build ignore

package main

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
	settings "github.com/adrianliechti/capybara/internal/guest"
)

func projectInputs(t *testing.T, inputs map[string]string) files.FS {
	t.Helper()
	return func(op uintptr, name string, offset uint64, data []byte) (int, error) {
		if op != disk.HostRead || offset != 0 {
			t.Fatalf("unexpected operation %d", op)
		}
		src, found := inputs[name]
		if !found {
			return 0, fs.ErrNotExist
		}
		return copy(data, src), nil
	}
}

func TestComposeLoad(t *testing.T) {
	inputs := map[string]string{
		"/mnt/main/demo/.env":   "TAG=19\n",
		"/mnt/main/demo/db.env": "USER=db\nTAG=old\n",
		"/mnt/main/demo/compose.yml": `name: team
services:
  app:
    image: busybox
    depends_on:
      db:
        condition: service_healthy
    ports: ["127.0.0.1:8888:80", "8888:53/udp"]
    networks:
      default:
        aliases: [app2]
    volumes: ["config:/files:ro"]
  db:
    image: "postgres:${TAG}"
    env_file: ./db.env
    environment:
      TAG: "${TAG}"
    healthcheck:
      test: ["CMD", "pg_isready"]
    volumes:
      - db:/var/lib/postgresql
    mem_limit: 512m
volumes:
  db: {}
  config:
    external: true
`,
	}
	var cmd settings.Project
	if err := cmd.Parse([]byte("-f demo/compose.yml up -d")); err != "" {
		t.Fatal(err)
	}
	for _, scope := range []string{"team", "shop"} {
		if scope != "team" {
			cmd.Name = []byte(scope)
		}
		plan, err := loadProject(context.Background(), projectInputs(t, inputs), cmd)
		if err != nil {
			t.Fatal(err)
		}
		if plan.project.Name != scope || plan.external != 2 || len(plan.services) != 2 {
			t.Fatalf("scope %q, plan %+v", scope, plan)
		}
		db, app := plan.services[0], plan.services[1]
		if db.config.Name != "db" || db.config.Image != "postgres:19" || db.memory != 512 || *db.config.Environment["TAG"] != "19" || *db.config.Environment["USER"] != "db" {
			t.Fatalf("database %+v", db)
		}
		if app.config.Name != "app" || !app.volumes[0].ReadOnly || app.volumes[0].name != "config" || db.volumes[0].name != scope+"_db" {
			t.Fatal(plan.resources)
		}
		if len(app.forwards) != 2 || len(app.names) != 2 || !strings.Contains(plan.resources, "memory=1536") || !strings.Contains(plan.resources, "127.0.0.1:8888:80/tcp") {
			t.Fatal(plan.resources, app.names)
		}
	}
}

func TestComposeReject(t *testing.T) {
	for _, tc := range []struct{ yaml, problem string }{
		{"a: {image: busybox, privileged: true}", "privileges"},
		{"a: {image: busybox, network_mode: host}", "network"},
		{"a: {image: busybox, volumes: ['/etc:/etc']}", "named volume"},
		{"a: {image: busybox, env_file: ../secret}", "inside"},
		{"a: {image: busybox, sysctls: {net.core.somaxconn: 1}}", "sysctls"},
		{"a: {image: busybox}\ninclude: [ignored.yml]", "include"},
		{"a: {build: .}", "published image"},
		{"a: {image: busybox, depends_on: [b]}\n  b: {image: busybox, depends_on: [a]}", "cycl"},
		{"a: {image: busybox, depends_on: {b: {condition: service_healthy}}}\n  b: {image: busybox}", "healthcheck"},
		{"a: {image: busybox, volumes: ['data:/a']}\n  b: {image: busybox, volumes: ['data:/b']}\nvolumes: {data: {}}", "already mounted"},
		{"a: {image: busybox, ports: ['9090:80']}\n  b: {image: busybox, ports: ['9090:81']}", "port"},
	} {
		_, err := loadProject(t.Context(), projectInputs(t, map[string]string{"/mnt/main/docker-compose.yaml": "services:\n  " + tc.yaml + "\n"}), settings.Project{})
		if err == nil || !strings.Contains(err.Error(), tc.problem) {
			t.Errorf("%s\nwanted %s, got %v", tc.yaml, tc.problem, err)
		}
	}
}

func TestComposeDiskPaths(t *testing.T) {
	const id = "by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305"
	for _, key := range []string{"archive", id} {
		root := "/mnt/" + key
		inputs := map[string]string{
			root + "/shop/.env": "DATA=" + root + "/.volumes/db\n",
			root + "/shop/compose.yaml": `services:
  db:
    image: postgres:19
    volumes: [data:/var/lib/postgresql, ./init:/init:ro]
volumes:
  data:
    name: "${DATA}"
    external: true
`,
		}
		cmd := settings.Project{Action: []byte("up"), File: []byte(root + "/shop/")}
		plan, err := loadProject(t.Context(), projectInputs(t, inputs), cmd)
		if err != nil {
			t.Fatal(err)
		}
		if plan.external != 1 || !strings.Contains(plan.resources, "mount="+root+"/.volumes/db:/0") || !strings.Contains(plan.resources, "mount="+root+"/shop/init:/1:ro") {
			t.Fatal(plan.resources)
		}
	}
}

func TestComposeDiskRoot(t *testing.T) {
	const root = "/mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/"
	inputs := map[string]string{
		root + "compose.yaml": `services:
  db:
    image: postgres:19
    volumes: [data:/var/lib/postgresql]
volumes:
  data: {}
`,
	}
	cmd := settings.Project{Action: []byte("up"), File: []byte(root)}
	plan, err := loadProject(t.Context(), projectInputs(t, inputs), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.services[0].volumes[0].name; got != "disk-842422f2_data" {
		t.Fatalf("automatic volume name %q", got)
	}
}
