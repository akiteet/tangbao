//go:build ade_measure

package nativeui

import (
	"context"
	"fmt"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
)

// Run with scripts/measure_ade.py. Times include frame construction and hit
// testing in MyGo's tester, but exclude the OS compositor. Discovery is
// scheduled at the launcher boundary so its cost is distinguishable from SQL.
func TestADEMeasurement(t *testing.T) {
	data := os.Getenv("ADE_MEASURE_DIR")
	state := os.Getenv("ADE_MEASURE_STATE")
	if data == "" || (state != "cold" && state != "restart") {
		t.Fatal("run scripts/measure_ade.py")
	}
	cwd := filepath.Join(data, "workspace")
	ctx := context.Background()
	tasks, err := strconv.Atoi(os.Getenv("ADE_MEASURE_TASKS"))
	if err != nil || tasks < 1 {
		t.Fatal("positive ADE_MEASURE_TASKS required")
	}
	if state == "cold" {
		if err := os.Mkdir(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		db, err := codedb.Open(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		project, err := db.UpsertProject(ctx, codedb.Project{RootPath: cwd, Name: "Measurement"})
		if err != nil {
			t.Fatal(err)
		}
		ws, err := db.CreateWorkspace(ctx, codedb.Workspace{ProjectID: project.ID, Cwd: cwd, Kind: codedb.WorkspaceKindPlainDir, Ownership: codedb.WorkspaceOwnershipUser})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < tasks; i++ {
			task, err := db.CreateTask(ctx, codedb.Task{ProjectID: project.ID, WorkspaceID: ws.ID, Title: fmt.Sprintf("Task %03d", i)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateSession(ctx, codedb.TaskSession{TaskID: task.ID, EngineID: "omp", Role: codedb.SessionRoleImplementer}); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

	}
	app, view := newTestAppInDir(t, data)
	svc := acphost.NewService(acphost.Deps{DataDir: data})
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Error(err)
		}
	})
	measure := func(phase string, fn func()) {
		fmt.Println("ADE_BEGIN", state, phase)
		start := time.Now()
		fn()
		fmt.Printf("ADE_END %s %s %.3f\n", state, phase, float64(time.Since(start))/float64(time.Millisecond))
	}
	measure("workspace", func() {
		click(t, view, "糖码")
		findRect(t, view, "新建标签")
		if len(app.code.tasks) != tasks {
			t.Fatalf("loaded %d tasks", len(app.code.tasks))
		}
	})
	app.deps.ACP = svc
	updates := make(chan func(), 32)
	measure("launcher", func() {
		click(t, view, "新建标签")
		app.beginCodeEngineRefresh(false, func(fn func()) { updates <- fn }, true)
		for app.code.enginesLoading {
			if eng, ok := app.codeEngineByID("omp"); ok && eng.Available {
				break
			}
			(<-updates)()
			view.Frame()
		}
		selectMeasureEngine(t, view, app)
	})
	measure("chat", func() {
		click(t, view, measureStartLabel)
		task := app.activeCodeTask()
		eng, ok := app.codeEngineByID("omp")
		if !ok {
			t.Fatal("omp missing")
		}
		app.startCodeACPSession(task, eng)
		if !svc.HasSession(task.TabID) {
			t.Fatal(app.code.sessions[task.TabID].lastError)
		}
	})
	for app.code.enginesLoading {
		(<-updates)()
	}

}

const measureStartLabel = "启动聊天"

func selectMeasureEngine(t *testing.T, view *ui.Tester, app *App) {
	if app.code.launchForm.engine != "omp" {
		t.Fatalf("active engine was not preselected: %q", app.code.launchForm.engine)
	}
	has(t, view, measureStartLabel)
}
