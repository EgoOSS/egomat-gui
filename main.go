package main

// egomat-gui — a small window and system-tray companion for the egomat CLI.
// It never touches images itself: every job is delegated to the installed
// egomat command, so all of egomat's safety behavior stays in one place.
//
// SPDX-License-Identifier: MIT

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/widget"
)

//go:embed icon.png
var iconPNG []byte

const appID = "com.github.alptekinege.egomat.gui"

var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".jfif": true,
	".webp": true, ".avif": true, ".gif": true, ".bmp": true,
	".tif": true, ".tiff": true, ".svg": true, ".svgz": true, ".ico": true,
}

// conflictLabels mirror the CLI's --on-conflict choices; the default is
// marked on its label and passed as no flag at all.
var conflictLabels = []string{"rename (default)", "skip", "overwrite", "ask"}

func conflictValue(label string) string {
	value := strings.TrimSuffix(label, " (default)")
	if !validConflicts[value] {
		return "rename"
	}
	return value
}

type gui struct {
	app fyne.App
	win fyne.Window

	files      []string
	lastIndex  int
	lastJob    *job
	cancel     context.CancelFunc
	jobDone    chan struct{}
	isRunning  bool
	isTrayOn   bool
	isVisible  bool
	isQuitting bool
	logLines   []string
	logBytes   int

	// The window's own dialog for the CLI's conflict prompt (--on-conflict
	// ask): egomat never opens a UI of its own. Touched only on the main
	// thread; conflictSkipAll is read from the job goroutine.
	conflictDialog  *dialog.CustomDialog
	conflictAnswer  chan string
	conflictSkipAll bool
	conflictMu      sync.Mutex

	filesList     *widget.List
	actionSelect  *widget.Select
	formatSelect  *widget.Select
	qualitySlide  *widget.Slider
	qualityLabel  *widget.Label
	levelSelect   *widget.Select
	geometry      *widget.Entry
	backupCheck   *widget.Check
	dryRunCheck   *widget.Check
	failFastCheck *widget.Check
	conflictSel   *widget.Select
	outdir        *widget.Entry
	suffix        *widget.Entry
	status        *widget.Label
	log           *widget.Entry
	runBtn        *widget.Button
	cancelBtn     *widget.Button
	trayShow      *fyne.MenuItem
	trayRepeat    *fyne.MenuItem
	trayMenu      *fyne.Menu

	convertPanel  *fyne.Container
	optimizePanel *fyne.Container
	resizePanel   *fyne.Container
}

func parseCLIArgs(args []string) (bool, []string) {
	noTray := false
	endOpts := false
	files := []string{}
	for _, arg := range args {
		if !endOpts {
			if arg == "--" {
				endOpts = true
				continue
			}
			if arg == "--no-tray" {
				noTray = true
				continue
			}
			if strings.HasPrefix(arg, "-") {
				// Unknown flags are ignored so the desktop entry can add extras.
				continue
			}
		}
		if p, err := filepath.Abs(arg); err == nil {
			files = append(files, p)
		}
	}
	return noTray, files
}

func main() {
	noTray, cliFiles := parseCLIArgs(os.Args[1:])

	a := app.NewWithID(appID)
	a.SetIcon(fyne.NewStaticResource("icon.png", iconPNG))

	g := &gui{
		app:       a,
		files:     []string{},
		lastIndex: -1,
		logLines:  []string{},
	}
	g.buildWindow()
	g.setupTray(!noTray)
	g.addPaths(cliFiles)
	g.refreshFiles()
	g.showWindow()
	a.Run()
}

func (g *gui) buildWindow() {
	g.win = g.app.NewWindow("Egomat")
	g.win.SetIcon(fyne.NewStaticResource("icon.png", iconPNG))
	g.win.Resize(fyne.NewSize(580, 660))
	g.win.CenterOnScreen()

	g.filesList = widget.NewList(
		func() int { return len(g.files) },
		func() fyne.CanvasObject { return widget.NewLabel("template") },
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			obj.(*widget.Label).SetText(g.files[id])
		},
	)
	g.filesList.OnSelected = func(id widget.ListItemID) { g.lastIndex = id }

	addBtn := widget.NewButton("Add images…", g.onAddFiles)
	addDirBtn := widget.NewButton("Add folder…", g.onAddFolder)
	removeBtn := widget.NewButton("Remove", g.onRemoveFile)
	clearBtn := widget.NewButton("Clear", g.onClearFiles)

	g.actionSelect = widget.NewSelect([]string{"Convert", "Optimize", "Resize"}, nil)
	g.actionSelect.Selected = "Convert"

	g.formatSelect = widget.NewSelect(
		[]string{"webp", "avif", "jpg", "png", "gif", "bmp", "tiff", "ico", "pdf"}, nil)
	g.formatSelect.Selected = "webp"

	g.qualitySlide = widget.NewSlider(1, 100)
	g.qualitySlide.Step = 1
	g.qualitySlide.SetValue(defaultQuality("webp"))
	g.qualityLabel = widget.NewLabel("82")
	g.qualitySlide.OnChanged = func(v float64) {
		g.qualityLabel.SetText(itoa(int(v)))
	}
	g.formatSelect.OnChanged = func(string) {
		g.qualitySlide.SetValue(defaultQuality(g.formatSelect.Selected))
		g.syncQualityControl()
	}

	g.levelSelect = widget.NewSelect([]string{"light", "balanced", "aggressive"}, nil)
	g.levelSelect.Selected = "balanced"
	g.backupCheck = widget.NewCheck("Keep a backup of the original", nil)

	g.geometry = widget.NewEntry()
	g.geometry.SetPlaceHolder("1920, 1920x1080, 800x800! …")

	g.outdir = widget.NewEntry()
	g.outdir.SetPlaceHolder("next to the source file")
	browseBtn := widget.NewButton("…", g.onBrowseOutdir)

	g.suffix = widget.NewEntry()
	g.suffix.SetPlaceHolder("none")

	g.conflictSel = widget.NewSelect(conflictLabels, nil)
	g.conflictSel.Selected = "rename (default)"

	// The dry-run plan toggle is kept apart from the per-action options and
	// always visible, so planning before writing is a deliberate choice a
	// user can see at a glance — never a hidden checkbox.
	g.dryRunCheck = widget.NewCheck("Plan first (dry run) — show what egomat would do, write nothing", nil)
	// Stop on first error is equally explicit: the CLI's own default (attempt
	// every input) stays what happens when the box is left unchecked.
	g.failFastCheck = widget.NewCheck("Stop on first error — by default every file is attempted", nil)

	g.convertPanel = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Format", g.formatSelect),
			widget.NewFormItem("Quality", container.NewBorder(nil, nil, nil, g.qualityLabel, g.qualitySlide)),
		),
	)
	g.optimizePanel = container.NewVBox(
		widget.NewForm(widget.NewFormItem("Level", g.levelSelect)),
		g.backupCheck,
	)
	g.resizePanel = container.NewVBox(
		widget.NewForm(widget.NewFormItem("Size", g.geometry)),
	)
	g.actionSelect.OnChanged = func(string) { g.showOptions() }

	g.status = widget.NewLabel("Ready.")
	g.log = widget.NewMultiLineEntry()
	g.log.Wrapping = fyne.TextWrapBreak
	g.log.Disable()

	g.runBtn = widget.NewButton("Run", g.onRun)
	g.runBtn.Importance = widget.HighImportance
	g.cancelBtn = widget.NewButton("Cancel", g.onCancel)
	g.cancelBtn.Disable()
	quitBtn := widget.NewButton("Quit", func() { g.quit() })

	top := container.NewVBox(
		container.NewBorder(nil, nil, widget.NewLabel("Action:"), g.actionSelect),
		g.convertPanel,
		container.NewBorder(nil, nil, nil, browseBtn, g.outdir),
		container.NewBorder(nil, nil, widget.NewLabel("Suffix:"), nil, g.suffix),
		container.NewBorder(nil, nil, widget.NewLabel("Conflicts:"), nil, g.conflictSel),
		container.NewHBox(addBtn, addDirBtn, removeBtn, clearBtn),
		widget.NewSeparator(),
		g.dryRunCheck,
		g.failFastCheck,
		widget.NewSeparator(),
	)
	center := container.NewVSplit(g.filesList, g.log)
	center.Offset = 0.55
	bottom := container.NewVBox(
		g.status,
		container.NewHBox(g.runBtn, g.cancelBtn, widget.NewLabel(""), quitBtn),
	)

	g.win.SetContent(container.NewBorder(top, bottom, nil, nil, center))
	g.win.SetOnDropped(func(_ fyne.Position, uris []fyne.URI) {
		dropped := make([]string, 0, len(uris))
		for _, u := range uris {
			if u != nil && u.Scheme() == "file" {
				dropped = append(dropped, u.Path())
			}
		}
		g.addPaths(dropped)
	})

	pref := g.app.Preferences()
	savedAction := pref.StringWithFallback("action", "Convert")
	switch savedAction {
	case "Convert", "Optimize", "Resize":
		g.actionSelect.Selected = savedAction
	default:
		g.actionSelect.Selected = "Convert"
	}
	savedFormat := strings.ToLower(pref.StringWithFallback("format", "webp"))
	if validFormats[savedFormat] {
		g.formatSelect.Selected = savedFormat
	} else {
		g.formatSelect.Selected = "webp"
	}
	savedLevel := strings.ToLower(pref.StringWithFallback("level", "balanced"))
	if validLevels[savedLevel] {
		g.levelSelect.Selected = savedLevel
	} else {
		g.levelSelect.Selected = "balanced"
	}
	g.geometry.SetText(pref.StringWithFallback("geometry", ""))
	g.outdir.SetText(pref.StringWithFallback("outdir", ""))
	g.suffix.SetText(pref.StringWithFallback("suffix", ""))
	savedConflict := pref.StringWithFallback("conflict", "rename (default)")
	if slices.Contains(conflictLabels, savedConflict) {
		g.conflictSel.Selected = savedConflict
	} else {
		g.conflictSel.Selected = "rename (default)"
	}
	g.backupCheck.SetChecked(pref.BoolWithFallback("backup", false))
	g.dryRunCheck.SetChecked(pref.BoolWithFallback("dryrun", false))
	g.failFastCheck.SetChecked(pref.BoolWithFallback("failfast", false))
	g.qualitySlide.SetValue(defaultQuality(g.formatSelect.Selected))
	g.syncQualityControl()
	g.showOptions()
}

func (g *gui) syncQualityControl() {
	if isLosslessFormat(g.formatSelect.Selected) {
		g.qualitySlide.Disable()
		g.qualityLabel.SetText("n/a")
		return
	}
	g.qualitySlide.Enable()
	g.qualityLabel.SetText(itoa(int(g.qualitySlide.Value)))
}

func (g *gui) setupTray(enabled bool) {
	desk, ok := g.app.(desktop.App)
	if !ok || !enabled {
		return
	}
	g.isTrayOn = true

	g.trayShow = fyne.NewMenuItem("Hide window", func() { g.toggleWindow() })
	g.trayRepeat = fyne.NewMenuItem("Repeat last action", func() { g.repeatLast() })
	g.trayRepeat.Disabled = true

	g.trayMenu = fyne.NewMenu("Egomat",
		g.trayShow,
		g.trayRepeat,
		fyne.NewMenuItemSeparator(),
		&fyne.MenuItem{Label: "Quit Egomat", IsQuit: true, Action: func() { g.quit() }},
	)
	desk.SetSystemTrayIcon(fyne.NewStaticResource("icon.png", iconPNG))
	desk.SetSystemTrayMenu(g.trayMenu)

	// Closing the window keeps the tray alive; quit comes from the tray menu
	// or the Quit button.
	g.win.SetCloseIntercept(func() {
		g.isVisible = false
		g.win.Hide()
		g.syncTray()
	})
}

func (g *gui) syncTray() {
	if g.trayShow == nil {
		return
	}
	if g.isVisible {
		g.trayShow.Label = "Hide window"
	} else {
		g.trayShow.Label = "Show window"
	}
	if g.trayRepeat != nil {
		g.trayRepeat.Disabled = g.lastJob == nil || g.isRunning
	}
	if g.trayMenu != nil {
		g.trayMenu.Refresh()
	}
}

func (g *gui) showWindow() {
	g.isVisible = true
	g.win.Show()
	g.win.RequestFocus()
	g.syncTray()
}

func (g *gui) toggleWindow() {
	if g.isVisible {
		g.isVisible = false
		g.win.Hide()
	} else {
		g.showWindow()
		return
	}
	g.syncTray()
}

func (g *gui) quit() {
	if g.isQuitting {
		return
	}
	g.isQuitting = true
	if !g.isRunning || g.jobDone == nil {
		g.app.Quit()
		return
	}
	done := g.jobDone
	if g.cancel != nil {
		g.cancel()
	}
	go func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		fyne.Do(func() { g.app.Quit() })
	}()
}

// ---------------------------------------------------------------------------
// File list
// ---------------------------------------------------------------------------

func (g *gui) onAddFiles() {
	d := dialog.NewFileOpen(func(rc fyne.URIReadCloser, err error) {
		if err != nil || rc == nil {
			return
		}
		defer rc.Close()
		g.addPaths([]string{rc.URI().Path()})
	}, g.win)
	d.SetFilter(storage.NewExtensionFileFilter([]string{
		".png", ".jpg", ".jpeg", ".jfif", ".webp", ".avif",
		".gif", ".bmp", ".tif", ".tiff", ".svg", ".svgz", ".ico",
	}))
	d.Show()
}

func (g *gui) onAddFolder() {
	dialog.ShowFolderOpen(func(dir fyne.ListableURI, err error) {
		if err != nil || dir == nil {
			return
		}
		g.addPaths(imagesIn(dir.Path()))
	}, g.win)
}

func (g *gui) addFile(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if !imageExts[strings.ToLower(filepath.Ext(p))] {
		return false
	}
	if slices.Contains(g.files, p) {
		return false
	}
	g.files = append(g.files, p)
	return true
}

func (g *gui) addPaths(paths []string) {
	changed := false
	for _, p := range paths {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			for _, f := range imagesIn(p) {
				if g.addFile(f) {
					changed = true
				}
			}
			continue
		}
		if g.addFile(p) {
			changed = true
		}
	}
	if changed {
		g.refreshFiles()
	}
}

func (g *gui) onRemoveFile() {
	if g.lastIndex < 0 || g.lastIndex >= len(g.files) {
		return
	}
	g.files = append(g.files[:g.lastIndex], g.files[g.lastIndex+1:]...)
	g.lastIndex = -1
	g.refreshFiles()
}

func (g *gui) onClearFiles() {
	g.files = nil
	g.lastIndex = -1
	g.refreshFiles()
}

func (g *gui) refreshFiles() {
	g.filesList.Refresh()
	g.status.SetText(itoa(len(g.files)) + " file(s) selected")
}

// ---------------------------------------------------------------------------
// Options
// ---------------------------------------------------------------------------

func (g *gui) showOptions() {
	g.convertPanel.Hide()
	g.optimizePanel.Hide()
	g.resizePanel.Hide()
	switch g.actionSelect.Selected {
	case "Optimize":
		g.optimizePanel.Show()
	case "Resize":
		g.resizePanel.Show()
	default:
		g.convertPanel.Show()
	}
	g.win.Content().Refresh()
}

func (g *gui) onBrowseOutdir() {
	dialog.ShowFolderOpen(func(dir fyne.ListableURI, err error) {
		if err != nil || dir == nil {
			return
		}
		g.outdir.SetText(dir.Path())
	}, g.win)
}

// ---------------------------------------------------------------------------
// Running jobs
// ---------------------------------------------------------------------------

func (g *gui) currentJob() (*job, string) {
	if len(g.files) == 0 {
		return nil, "add at least one image first"
	}
	quality := int(g.qualitySlide.Value)
	if isLosslessFormat(g.formatSelect.Selected) {
		quality = 0
	}
	j := &job{
		files:      append([]string(nil), g.files...),
		format:     g.formatSelect.Selected,
		quality:    quality,
		level:      g.levelSelect.Selected,
		geometry:   strings.TrimSpace(g.geometry.Text),
		outDir:     strings.TrimSpace(g.outdir.Text),
		suffix:     strings.TrimSpace(g.suffix.Text),
		onConflict: conflictValue(g.conflictSel.Selected),
		backup:     g.backupCheck.Checked,
		dryRun:     g.dryRunCheck.Checked,
		failFast:   g.failFastCheck.Checked,
	}
	switch g.actionSelect.Selected {
	case "Convert":
		j.action = "convert"
	case "Optimize":
		j.action = "optimize"
	case "Resize":
		j.action = "resize"
	default:
		return nil, "choose an action first"
	}
	if problem := j.validate(); problem != "" {
		return nil, problem
	}
	return j, ""
}

func (g *gui) onRun() {
	if g.isRunning {
		return
	}
	j, problem := g.currentJob()
	if problem != "" {
		g.status.SetText(problem)
		return
	}
	g.savePrefs()
	g.startJob(j)
}

func (g *gui) startJob(j *job) {
	if g.isRunning || j == nil {
		return
	}
	if problem := j.validate(); problem != "" {
		g.status.SetText(problem)
		return
	}

	bin, err := findEgomat()
	if err != nil {
		msg := err.Error()
		g.status.SetText(msg)
		g.log.SetText(msg)
		return
	}

	g.lastJob = j
	g.resetConflictSkipAll()
	g.logLines = g.logLines[:0]
	g.logBytes = 0
	g.log.SetText("")
	g.isRunning = true
	g.runBtn.Disable()
	g.cancelBtn.Enable()
	g.syncTray()
	if j.dryRun {
		g.status.SetText("Planning egomat " + j.action + " (dry run, nothing is written)…")
	} else {
		g.status.SetText("Running egomat " + j.action + "…")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	g.cancel = cancel
	g.jobDone = done

	go func() {
		err := runJob(ctx, bin, j, func(line string) {
			fyne.Do(func() { g.appendLog(line) })
		}, g.askConflict)
		close(done)
		fyne.Do(func() { g.finishJob(j, err) })
	}()
}

func (g *gui) repeatLast() {
	if g.lastJob == nil {
		return
	}
	if !g.isVisible {
		g.showWindow()
	}
	if !g.isRunning {
		g.startJob(g.lastJob)
	}
}

func (g *gui) onCancel() {
	if g.cancel != nil {
		g.status.SetText("Cancelling…")
		g.cancel()
	}
}

func (g *gui) finishJob(j *job, err error) {
	g.isRunning = false
	g.cancel = nil
	g.jobDone = nil
	// If a conflict dialog is still open, close it and release the prompt
	// goroutine; the choice no longer matters once the job has ended.
	g.answerConflict("skip")
	g.runBtn.Enable()
	g.cancelBtn.Disable()

	text := "Done: " + j.action + " finished."
	title := "Egomat"
	if j.dryRun {
		text = "Done: " + j.action + " plan finished. Nothing was written."
		title = "Egomat — plan"
	}
	switch {
	case errors.Is(err, context.Canceled):
		text = "Cancelled."
		title = "Egomat — cancelled"
	case err != nil:
		text = "Failed: " + err.Error()
		title = "Egomat — failed"
	}
	g.status.SetText(text)
	g.syncTray()
	if !g.isQuitting {
		g.app.SendNotification(fyne.NewNotification(title, text))
	}
}

// ---------------------------------------------------------------------------
// Conflict policy (the window's half of --on-conflict ask)
// ---------------------------------------------------------------------------

// askConflict answers egomat's per-file conflict prompt through the
// window's own dialog, so --on-conflict ask never hands the child a UI.
// It runs on the job's prompt goroutine and blocks until the user chooses
// (or the job ends and the dialog is dismissed); cancellation and quit
// stay responsive in the meantime because this goroutine is not the one
// reading the child's output.
func (g *gui) askConflict(name string) string {
	g.conflictMu.Lock()
	skipAll := g.conflictSkipAll
	g.conflictMu.Unlock()
	if skipAll {
		return "skip"
	}
	answer := make(chan string, 1)
	ready := make(chan struct{})
	fyne.Do(func() {
		defer close(ready)
		if !g.isRunning {
			// The job ended before the dialog could open; answer skip so
			// this prompt goroutine does not linger.
			answer <- "skip"
			return
		}
		if !g.isVisible {
			g.showWindow()
		}
		prompt := widget.NewLabel(name + " already exists. What should egomat do?")
		prompt.Wrapping = fyne.TextWrapWord
		d := dialog.NewCustomWithoutButtons("Output file exists", container.NewVBox(
			prompt,
			widget.NewButton("Rename to a unique name", func() { g.answerConflict("rename") }),
			widget.NewButton("Overwrite the existing file", func() { g.answerConflict("overwrite") }),
			widget.NewButton("Skip this file", func() { g.answerConflict("skip") }),
			widget.NewButton("Skip every remaining conflict", func() {
				g.conflictMu.Lock()
				g.conflictSkipAll = true
				g.conflictMu.Unlock()
				g.answerConflict("skip")
			}),
		), g.win)
		g.conflictDialog = d
		g.conflictAnswer = answer
		d.Show()
	})
	<-ready
	return <-answer
}

// answerConflict records the user's choice from the open dialog. Runs on
// the main thread; the first choice wins.
func (g *gui) answerConflict(v string) {
	if ch := g.conflictAnswer; ch != nil {
		select {
		case ch <- v:
		default:
		}
	}
	g.hideConflictDialog()
}

func (g *gui) hideConflictDialog() {
	if g.conflictDialog != nil {
		g.conflictDialog.Hide()
		g.conflictDialog = nil
		g.conflictAnswer = nil
	}
}

func (g *gui) resetConflictSkipAll() {
	g.conflictMu.Lock()
	g.conflictSkipAll = false
	g.conflictMu.Unlock()
}

// maxLogLines keeps the log entry bounded during long jobs: once the
// cap is reached, the oldest lines are dropped for each new one.
const (
	maxLogLines     = 2000
	maxLogBytes     = 1 << 20
	maxLogLineBytes = 16 << 10
)

func boundLogLine(line string) string {
	if len(line) <= maxLogLineBytes {
		return line
	}
	const marker = "… (line truncated)"
	end := maxLogLineBytes - len(marker)
	for end > 0 && !utf8.ValidString(line[:end]) {
		end--
	}
	return line[:end] + marker
}

func (g *gui) appendLog(line string) {
	for _, line := range strings.Split(line, "\n") {
		line = boundLogLine(line)
		if len(g.logLines) > 0 {
			g.logBytes++ // newline separator in the rendered log
		}
		g.logLines = append(g.logLines, line)
		g.logBytes += len(line)
	}
	for len(g.logLines) > maxLogLines || g.logBytes > maxLogBytes {
		removed := len(g.logLines[0])
		g.logLines[0] = ""
		g.logLines = g.logLines[1:]
		if len(g.logLines) > 0 {
			removed++ // separator between the removed line and its successor
		}
		g.logBytes -= removed
	}
	if g.log != nil {
		g.log.SetText(strings.Join(g.logLines, "\n"))
	}
}

func (g *gui) savePrefs() {
	p := g.app.Preferences()
	p.SetString("action", g.actionSelect.Selected)
	p.SetString("format", g.formatSelect.Selected)
	p.SetString("level", g.levelSelect.Selected)
	p.SetString("geometry", g.geometry.Text)
	p.SetString("outdir", g.outdir.Text)
	p.SetString("suffix", g.suffix.Text)
	p.SetString("conflict", g.conflictSel.Selected)
	p.SetBool("backup", g.backupCheck.Checked)
	p.SetBool("dryrun", g.dryRunCheck.Checked)
	p.SetBool("failfast", g.failFastCheck.Checked)
}
