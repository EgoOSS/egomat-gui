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
	"sync/atomic"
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

// imageExts are the extensions the file dialog offers first. They mirror
// the CLI's own list of formats it can read. The window does not refuse a
// file for its name: egomat reads a format from the content, and a file
// whose name lies about it is still a file egomat can convert.
var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".jpe": true, ".jfif": true,
	".webp": true, ".avif": true, ".gif": true, ".bmp": true,
	".tif": true, ".tiff": true, ".svg": true, ".svgz": true, ".ico": true,
}

// imageExtList returns the accepted extensions sorted, so the file-dialog
// filter and the file-list check share one source of truth and can never
// drift apart.
func imageExtList() []string {
	out := make([]string, 0, len(imageExts))
	for ext := range imageExts {
		out = append(out, ext)
	}
	slices.Sort(out)
	return out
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

// maxRememberedValue bounds what the window keeps in its preferences, so a
// pasted-in path cannot grow the settings file without limit.
const maxRememberedValue = 4096

// rememberedGeometry returns the size the window is willing to remember: a
// size the CLI would accept. A value the CLI refuses is not restored
// either, so the window never shows a size that cannot be run.
func rememberedGeometry(s string) string {
	if s == "" || len(s) > maxRememberedValue {
		return ""
	}
	if !validGeometry(s) {
		return ""
	}
	return s
}

// rememberedSuffix returns the suffix the window is willing to remember:
// one the CLI would accept as part of an output file name.
func rememberedSuffix(s string) string {
	if s == "" || len(s) > maxRememberedValue {
		return ""
	}
	if !validSuffix(s) {
		return ""
	}
	return s
}

// rememberedPath returns the folder the window is willing to remember: a
// path the CLI can be given, and short enough to keep in the settings file.
func rememberedPath(s string) string {
	if s == "" || len(s) > maxRememberedValue {
		return ""
	}
	if strings.IndexByte(s, 0) >= 0 {
		return ""
	}
	return s
}

type gui struct {
	app fyne.App
	win fyne.Window

	files      []string
	lastIndex  int
	lastJob    *job
	cancel     context.CancelFunc
	jobDone    chan struct{}
	jobMu      sync.Mutex
	isRunning  bool
	isTrayOn   bool
	isVisible  bool
	isQuitting bool
	// shutdown is set by Fyne's stop hook, which can run after the window is
	// already torn down. It tells the job goroutine not to touch widgets then.
	shutdown atomic.Bool
	// shutdownCh is closed by the same hook. A prompt waiting for the user
	// waits on it as well, so it never outlives the app: the answer the
	// window would have given is "write nothing" instead.
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
	logLines     []string
	logBytes     int

	// The child can print far faster than the window can repaint. Lines are
	// therefore collected in a bounded queue and drained by a single main-
	// thread flush instead of one fyne.Do closure per line, which would grow
	// without limit under a chatty (or hostile) child.
	logMu           sync.Mutex
	logPending      []string
	logPendingBytes int
	logDropped      int
	logScheduled    bool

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

// parseCLIArgs reads the window's own arguments: the files to start with
// and the options it knows. An argument that is neither a known option nor
// a path is reported as ignored rather than dropped in silence, so a name
// that starts with a dash is never lost without a word.
func parseCLIArgs(args []string) (noTray bool, files []string, ignored []string) {
	endOpts := false
	files = []string{}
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
				// Unknown flags are ignored so the desktop entry can add
				// extras, but the user is told they were passed over.
				ignored = append(ignored, arg)
				continue
			}
		}
		if p, err := filepath.Abs(arg); err == nil {
			files = append(files, p)
		}
	}
	return noTray, files, ignored
}

func main() {
	noTray, cliFiles, ignoredArgs := parseCLIArgs(os.Args[1:])

	a := app.NewWithID(appID)
	a.SetIcon(fyne.NewStaticResource("icon.png", iconPNG))

	g := &gui{
		app:        a,
		files:      []string{},
		lastIndex:  -1,
		logLines:   []string{},
		shutdownCh: make(chan struct{}),
	}
	g.buildWindow()
	g.installShutdownGuard()
	g.setupTray(!noTray)
	_, refused := g.addPaths(cliFiles)
	g.refreshFiles()
	g.reportStartup(ignoredArgs, refused)
	g.showWindow()
	a.Run()
}

// reportStartup tells the user what the window left out of the batch it
// was started with. A path that is not there, and an argument that is
// neither a known option nor a path, are counted and named: a file the
// user asked for is never lost without a word.
func (g *gui) reportStartup(ignoredArgs []string, refused int) {
	var notes []string
	if len(ignoredArgs) > 0 {
		notes = append(notes, itoa(len(ignoredArgs))+
			" argument(s) ignored (use -- before a name that starts with a dash)")
	}
	if refused > 0 {
		notes = append(notes, itoa(refused)+" path(s) could not be added")
	}
	if len(notes) == 0 {
		return
	}
	g.status.SetText(g.status.Text + " — " + strings.Join(notes, "; "))
}

// installShutdownGuard makes every way out of the app cancel the active
// job and give its process group time to clean up. The Quit path already
// does this, but a signal or session logout stops Fyne's driver directly;
// this hook is the backstop that keeps that path from orphaning egomat.
func (g *gui) installShutdownGuard() {
	g.app.Lifecycle().SetOnStopped(func() {
		g.shutdownOnce.Do(func() {
			g.shutdown.Store(true)
			if g.shutdownCh != nil {
				close(g.shutdownCh)
			}
			// Release a prompt that is waiting for the user. Only the
			// answer is touched here: the window may already be gone, so
			// no widget is called on this path.
			g.releaseConflictPrompt("skip")
		})
		cancel, done := g.activeJob()
		if cancel != nil {
			cancel()
		}
		if done == nil {
			return
		}
		// SIGTERM goes out immediately, SIGKILL follows after 2 s, and the
		// pipes are force-closed at 3 s; four seconds covers all three.
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
	})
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
			label := obj.(*widget.Label)
			text := sanitizeDisplay(g.files[id])
			if g.isFolder(id) {
				// A folder is one entry, not one file: egomat walks it
				// when the job runs, so the list says so rather than
				// counting a file that is not there yet.
				text += " (folder — egomat walks it)"
			}
			label.SetText(text)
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
	// Install the interception in both modes. With a tray, closing hides the
	// window and keeps the app alive. Without one it must still go through
	// quit, so a running job is cancelled and its process group reaped
	// instead of being orphaned by an immediate app exit.
	g.win.SetCloseIntercept(func() {
		if g.isTrayOn {
			g.isVisible = false
			g.win.Hide()
			g.syncTray()
			return
		}
		g.quit()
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
	g.geometry.SetText(rememberedGeometry(pref.StringWithFallback("geometry", "")))
	g.outdir.SetText(rememberedPath(pref.StringWithFallback("outdir", "")))
	g.suffix.SetText(rememberedSuffix(pref.StringWithFallback("suffix", "")))
	savedConflict := pref.StringWithFallback("conflict", "rename (default)")
	if slices.Contains(conflictLabels, savedConflict) {
		g.conflictSel.Selected = savedConflict
	} else {
		g.conflictSel.Selected = "rename (default)"
	}
	g.backupCheck.SetChecked(pref.BoolWithFallback("backup", false))
	g.dryRunCheck.SetChecked(pref.BoolWithFallback("dryrun", false))
	g.failFastCheck.SetChecked(pref.BoolWithFallback("failfast", false))
	// The quality is remembered as the user left it. A format that was
	// never chosen still starts at the CLI's own default for it, so the
	// first run of a new format behaves like the command line.
	if q := pref.IntWithFallback("quality", 0); q >= 1 && q <= 100 {
		g.qualitySlide.SetValue(float64(q))
	} else {
		g.qualitySlide.SetValue(defaultQuality(g.formatSelect.Selected))
	}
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
		// Deliberately not IsQuit: Fyne would stop the app before quit can
		// cancel the job and wait for egomat's traps to clean up.
		fyne.NewMenuItem("Quit Egomat", func() { g.quit() }),
	)
	desk.SetSystemTrayIcon(fyne.NewStaticResource("icon.png", iconPNG))
	desk.SetSystemTrayMenu(g.trayMenu)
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

func (g *gui) setActiveJob(cancel context.CancelFunc, done chan struct{}) {
	g.jobMu.Lock()
	g.cancel = cancel
	g.jobDone = done
	g.jobMu.Unlock()
}

func (g *gui) clearActiveJob() {
	g.jobMu.Lock()
	g.cancel = nil
	g.jobDone = nil
	g.jobMu.Unlock()
}

func (g *gui) activeJob() (context.CancelFunc, chan struct{}) {
	g.jobMu.Lock()
	defer g.jobMu.Unlock()
	return g.cancel, g.jobDone
}

func (g *gui) quit() {
	if g.isQuitting {
		return
	}
	g.isQuitting = true
	cancel, done := g.activeJob()
	if !g.isRunning || done == nil {
		g.app.Quit()
		return
	}
	if g.status != nil {
		g.status.SetText("Stopping the running job…")
	}
	if cancel != nil {
		cancel()
	}
	go func() {
		// The cap must outlast the job's own teardown: SIGTERM first,
		// SIGKILL escalation 2 s later, pipes force-closed by WaitDelay at
		// 3 s. Quitting earlier could exit the process before the group
		// ever receives SIGKILL and leave an orphaned encoder behind.
		select {
		case <-done:
		case <-time.After(4 * time.Second):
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
	d.SetFilter(storage.NewExtensionFileFilter(imageExtList()))
	d.Show()
}

func (g *gui) onAddFolder() {
	dialog.ShowFolderOpen(func(dir fyne.ListableURI, err error) {
		if err != nil || dir == nil {
			return
		}
		g.addPaths([]string{dir.Path()})
	}, g.win)
}

// addInput adds one path to the list: a file, or a folder the CLI walks on
// its own.
//
// A file is not refused for its name. egomat reads the format from the
// content, so a file called "photo.raw" that holds a PNG is an image to
// egomat, and the window would have no business dropping it. What cannot
// be read is reported by the CLI, per file.
//
// The window never expands a folder itself. The CLI's rules for one are
// the ones that count — hidden entries pruned, directory symlinks not
// followed, non-image files counted as skipped inputs — and they live in
// one place, so a folder behaves the same whether it was dropped, chosen,
// or named at startup.
func (g *gui) addInput(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil {
		return false
	}
	if !st.IsDir() && !st.Mode().IsRegular() {
		return false
	}
	if slices.Contains(g.files, p) {
		return false
	}
	g.files = append(g.files, p)
	return true
}

// addPaths adds the given paths to the list. It reports how many were
// added and how many were left out: a path that is not there, or not a
// file or a folder, is counted as refused rather than dropped in silence.
func (g *gui) addPaths(paths []string) (added int, refused int) {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if g.addInput(p) {
			added++
			continue
		}
		if !slices.Contains(g.files, p) {
			refused++
		}
	}
	if added > 0 {
		g.refreshFiles()
	}
	return added, refused
}

// isFolder reports whether the list entry at id is a directory.
func (g *gui) isFolder(id widget.ListItemID) bool {
	if id < 0 || id >= len(g.files) {
		return false
	}
	st, err := os.Stat(g.files[id])
	return err == nil && st.IsDir()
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
	files, folders := 0, 0
	for id := range g.files {
		if g.isFolder(widget.ListItemID(id)) {
			folders++
			continue
		}
		files++
	}
	switch {
	case folders == 0:
		g.status.SetText(itoa(files) + " file(s) selected")
	case files == 0:
		g.status.SetText(itoa(folders) + " folder(s) selected — egomat walks them")
	default:
		g.status.SetText(itoa(files) + " file(s), " + itoa(folders) +
			" folder(s) selected")
	}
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
		msg := sanitizeDisplay(err.Error())
		g.status.SetText(msg)
		g.log.SetText(msg)
		return
	}

	g.lastJob = j
	g.resetConflictSkipAll()
	g.logLines = g.logLines[:0]
	g.logBytes = 0
	g.logMu.Lock()
	g.logPending = nil
	g.logPendingBytes = 0
	g.logDropped = 0
	g.logScheduled = false
	g.logMu.Unlock()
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
	g.setActiveJob(cancel, done)

	go func() {
		err := runJob(ctx, bin, j, g.queueLog, g.askConflict)
		close(done)
		if g.shutdown.Load() {
			return
		}
		fyne.Do(func() { g.finishJob(j, err) })
	}()
}

func (g *gui) repeatLast() {
	// Reaching this from the tray while a job runs must not start a second
	// child in the first job's process group; startJob checks again, for
	// the window's own buttons.
	if g.lastJob == nil || g.shutdown.Load() || g.isRunning {
		return
	}
	if !g.isVisible {
		g.showWindow()
	}
	g.startJob(g.lastJob)
}

func (g *gui) onCancel() {
	if cancel, _ := g.activeJob(); cancel != nil {
		g.status.SetText("Cancelling…")
		cancel()
	}
}

func (g *gui) finishJob(j *job, err error) {
	if g.shutdown.Load() {
		return
	}
	// Drain whatever the child printed before the queue's own scheduled
	// flush gets a turn, so the log is complete when the status changes.
	g.flushLog()
	g.isRunning = false
	g.clearActiveJob()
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
		text = "Failed: " + sanitizeDisplay(err.Error())
		title = "Egomat — failed"
	}
	g.status.SetText(sanitizeDisplay(text))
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
//
// Every dialog owns a fresh buffered answer channel that its buttons
// capture directly, and the open dialog is recorded under conflictMu
// together with that channel. A choice therefore can only reach the dialog
// that asked for it, and the job-side dismissal (finishJob, shutdown)
// always releases exactly one blocked prompt without ever blocking itself.
//
// The wait also ends when the app stops: a prompt that nobody can answer
// any more gives the safe answer itself, so the child is never left
// waiting on a window that is already gone.
func (g *gui) askConflict(name string) string {
	if g.shutdown.Load() {
		return "skip"
	}
	select {
	case <-g.shutdownCh:
		// The app is already stopping: there is no window left to ask.
		return "skip"
	default:
	}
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
		if g.shutdown.Load() || !g.isRunning {
			// The job ended, or the app is stopping, before the dialog
			// could open; answer skip so this prompt goroutine does not
			// linger.
			answer <- "skip"
			return
		}
		if !g.isVisible {
			g.showWindow()
		}
		choose := func(v string) {
			select {
			case answer <- v:
			default:
			}
			g.hideConflictDialog(v)
		}
		prompt := widget.NewLabel(sanitizeDisplay(name) + " already exists. What should egomat do?")
		prompt.Wrapping = fyne.TextWrapWord
		d := dialog.NewCustomWithoutButtons("Output file exists", container.NewVBox(
			prompt,
			widget.NewButton("Rename to a unique name", func() { choose("rename") }),
			widget.NewButton("Overwrite the existing file", func() { choose("overwrite") }),
			widget.NewButton("Skip this file", func() { choose("skip") }),
			widget.NewButton("Skip every remaining conflict", func() {
				g.conflictMu.Lock()
				g.conflictSkipAll = true
				g.conflictMu.Unlock()
				choose("skip")
			}),
		), g.win)
		g.conflictMu.Lock()
		g.conflictDialog = d
		g.conflictAnswer = answer
		g.conflictMu.Unlock()
		d.Show()
	})
	select {
	case <-ready:
	case <-g.shutdownCh:
		// The app is stopping before the dialog could open: nothing will
		// ever answer, so the prompt gives the safe answer itself.
		return "skip"
	}
	select {
	case v := <-answer:
		return v
	case <-g.shutdownCh:
		// The app is stopping: no answer will ever come, so the prompt
		// gives the safe one itself instead of waiting for a window that
		// is already gone.
		return "skip"
	}
}

// answerConflict dismisses the open conflict dialog with v on behalf of
// the job itself (it ended, or the user cancelled), releasing the prompt
// goroutine that is blocked on it. Runs on the main thread; the delivery
// cannot block, so it is always safe on the path that must never stall.
func (g *gui) answerConflict(v string) {
	g.hideConflictDialog(v)
}

// hideConflictDialog closes the open conflict dialog, delivering v to the
// prompt goroutine that asked for it. Nothing is recorded any more, so a
// job starting its next dialog cannot race the dismissal.
//
// It touches a widget, so it runs on the main thread only.
func (g *gui) hideConflictDialog(v string) {
	g.conflictMu.Lock()
	d := g.conflictDialog
	ch := g.conflictAnswer
	g.conflictDialog = nil
	g.conflictAnswer = nil
	g.conflictMu.Unlock()
	if d != nil {
		d.Hide()
	}
	g.deliverConflictAnswer(ch, v)
}

// releaseConflictPrompt delivers v to a waiting prompt without touching
// any widget. It is the path for a shutdown, where the window may already
// be torn down and a widget call would be unsafe.
func (g *gui) releaseConflictPrompt(v string) {
	g.conflictMu.Lock()
	ch := g.conflictAnswer
	g.conflictDialog = nil
	g.conflictAnswer = nil
	g.conflictMu.Unlock()
	g.deliverConflictAnswer(ch, v)
}

// deliverConflictAnswer hands v to the prompt goroutine. The delivery
// cannot block: a prompt that already has its answer keeps it.
func (g *gui) deliverConflictAnswer(ch chan string, v string) {
	if ch == nil {
		return
	}
	select {
	case ch <- v:
	default:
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

	// The pending queue is bounded too. Without this, a child that prints
	// faster than Fyne repaints would enqueue one closure (and one string)
	// per line without limit, even though the visible log is capped.
	maxPendingLogLines = maxLogLines * 2
	maxPendingLogBytes = 1 << 20
)

// bidiControls are the invisible characters that let a name lie about what
// it is. A right-to-left override turns "gnp.exe" into "exe.png" on
// screen, and an isolate can hide the rest of a line from whoever reads
// it. They are stripped from every name and every line the window shows,
// so what the window displays is what the file is really called.
//
// The zero-width joiner and non-joiner are deliberately left alone: they
// carry meaning in emoji sequences and in scripts that join letters.
var bidiControls = map[rune]bool{
	'\u00ad': true, // soft hyphen
	'\u200e': true, // left-to-right mark
	'\u200f': true, // right-to-left mark
	'\u202a': true, // left-to-right embedding
	'\u202b': true, // right-to-left embedding
	'\u202c': true, // pop directional formatting
	'\u202d': true, // left-to-right override
	'\u202e': true, // right-to-left override
	'\u2066': true, // left-to-right isolate
	'\u2067': true, // right-to-left isolate
	'\u2068': true, // first strong isolate
	'\u2069': true, // pop directional isolate
	'\ufeff': true, // zero width no-break space
}

// sanitizeDisplay removes C0 controls, DEL, and UTF-8 C1 controls from text
// that comes from the file system or the child, matching the CLI's
// sanitize_display. A file name is data, never an instruction: an escape
// sequence or newline must not rewrite the window's log or file list.
// Invalid UTF-8 is dropped so every label receives a well-formed string.
//
// The invisible direction controls are removed as well. The CLI writes
// them to a terminal, where they are at least visible as odd columns;
// in a window they would reorder a name silently, so the window shows
// the name as it is.
func sanitizeDisplay(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || bidiControls[r] {
			return -1
		}
		return r
	}, s)
}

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

// queueLog accepts a line from the job goroutine. It bounds the line and
// appends it to a capped queue, scheduling at most one main-thread flush
// for the whole batch. Emitting straight through fyne.Do per line would
// make the UI queue an unbounded memory sink under heavy child output.
func (g *gui) queueLog(line string) {
	if g.shutdown.Load() {
		return
	}
	line = boundLogLine(sanitizeDisplay(line))

	g.logMu.Lock()
	if len(g.logPending) >= maxPendingLogLines ||
		g.logPendingBytes+len(line) > maxPendingLogBytes {
		g.logDropped++
		g.logMu.Unlock()
		return
	}
	g.logPending = append(g.logPending, line)
	g.logPendingBytes += len(line)
	schedule := !g.logScheduled
	g.logScheduled = true
	g.logMu.Unlock()

	if schedule {
		fyne.Do(g.flushLog)
	}
}

// flushLog drains the pending queue on the main thread. Dropped lines are
// reported rather than silently vanishing: the end-of-job summary is more
// useful than a log that pretends it was complete.
func (g *gui) flushLog() {
	g.logMu.Lock()
	pending := g.logPending
	dropped := g.logDropped
	g.logPending = nil
	g.logPendingBytes = 0
	g.logDropped = 0
	g.logScheduled = false
	g.logMu.Unlock()

	// Never touch widgets once Fyne has stopped: the event loop may already
	// have destroyed the canvases this log would repaint.
	if g.shutdown.Load() {
		return
	}
	if dropped > 0 {
		marker := "egomat-gui: dropped " + itoa(dropped) +
			" log line(s); the window could not keep up"
		pending = append(pending, marker)
	}
	if len(pending) > 0 {
		g.appendLogLines(pending)
	}
}

func (g *gui) appendLog(line string) {
	g.appendLogLines(strings.Split(line, "\n"))
}

func (g *gui) appendLogLines(lines []string) {
	for _, line := range lines {
		line = boundLogLine(sanitizeDisplay(line))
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
	// Remember exactly what a job would use: currentJob trims these
	// before validation, so the saved values are trimmed the same way.
	// A value the CLI would refuse is not remembered at all, so the
	// window never restores a setting that cannot be run.
	p.SetString("geometry", rememberedGeometry(strings.TrimSpace(g.geometry.Text)))
	p.SetString("outdir", rememberedPath(strings.TrimSpace(g.outdir.Text)))
	p.SetString("suffix", rememberedSuffix(strings.TrimSpace(g.suffix.Text)))
	p.SetString("conflict", g.conflictSel.Selected)
	p.SetBool("backup", g.backupCheck.Checked)
	p.SetBool("dryrun", g.dryRunCheck.Checked)
	p.SetBool("failfast", g.failFastCheck.Checked)
	p.SetInt("quality", int(g.qualitySlide.Value))
}
