package main

// Installing, updating and removing services. An installation can be cancelled
// or interrupted at any point and continues from what is already complete.
import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var nativeLocales = map[string]string{"zh-CN": "zh-CN", "en": "en-US"}

type nativeRequest struct {
	items  []string
	bundle bool
	// folder is the shared media folder for a bundle, else the service's own.
	folder string
	locale string
}

// folderFor is where a service keeps its files unless the user chose another.
func folderFor(id, media string) string {
	if folder := nativeSoftwareByID[id].folder; folder != "" {
		return filepath.Join(media, filepath.FromSlash(folder))
	}
	return ""
}

func (n *nativeManager) install(request nativeRequest) error {
	if len(request.items) == 0 {
		return errors.New("invalid_request")
	}
	for i, id := range request.items {
		if _, ok := nativeSoftwareByID[id]; !ok || slices.Contains(request.items[:i], id) || !request.bundle && len(request.items) > 1 {
			return errors.New("invalid_request")
		}
		if code, _ := n.nativeProblem(id); code != "" {
			return errors.New(code)
		}
	}
	folders, media := map[string]string{}, n.mediaFolder()
	if request.folder != "" {
		folder, err := n.cleanMediaFolder(request.folder)
		if err != nil {
			return err
		}
		media = folder
		if software := nativeSoftwareByID[request.items[0]]; !request.bundle && software.folder != "" {
			folders[software.id] = folder
			// The rest of the media folder is where this one was put.
			media = n.mediaFolder()
			if suffix := string(filepath.Separator) + filepath.FromSlash(software.folder); strings.HasSuffix(folder, suffix) {
				media = strings.TrimSuffix(folder, suffix)
			} else if software.folder == "." {
				media = folder
			}
			if clean, err := n.cleanMediaFolder(media); err != nil || clean != media {
				media = folder
			}
		}
	}
	for _, id := range request.items {
		if folders[id] == "" {
			folders[id] = folderFor(id, media)
		}
		if folders[id] != "" {
			if err := n.prepareFolder(folders[id]); err != nil {
				return err
			}
		}
	}
	locale := nativeLocales[request.locale]
	if locale == "" {
		locale = "en-US"
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if job := n.state.Job; job != nil && !job.finished() {
		for _, item := range job.Items {
			if slices.Contains(request.items, item.ID) && (item.State == "waiting" || item.State == "installing") {
				return errors.New("service_busy")
			}
		}
	}
	added := []nativeItem{}
	for _, id := range request.items {
		s := n.state.Services[id]
		if s != nil && s.Installed && !s.Removed {
			if !request.bundle {
				return errors.New("already_installed")
			}
			added = append(added, nativeItem{ID: id, State: "ready"})
			continue
		}
		if s == nil {
			s = &nativeService{ID: id, Username: nativeUser, Password: tokenURLSafe(15), Token: tokenHex(16)}
			n.state.Services[id] = s
		}
		s.Installed, s.Removed, s.Stopped, s.Previous = false, false, false, ""
		s.Folder, s.Locale = folders[id], locale
		added = append(added, nativeItem{ID: id, State: "waiting"})
	}
	n.state.Media = media
	if media == defaultMediaFolder(n.store) {
		n.state.Media = ""
	}
	if job := n.state.Job; job == nil || job.finished() {
		n.state.Job = &nativeJob{Bundle: request.bundle, Items: added}
	} else {
		job.Items = slices.DeleteFunc(job.Items, func(item nativeItem) bool { return slices.Contains(request.items, item.ID) })
		job.Items = append(job.Items, added...)
	}
	if err := n.saveLocked(); err != nil {
		return err
	}
	n.poke()
	return nil
}

func (j *nativeJob) finished() bool {
	return !slices.ContainsFunc(j.Items, func(item nativeItem) bool { return item.State == "waiting" || item.State == "installing" })
}

func (n *nativeManager) poke() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// updateJob changes the items of the current job. Caller must not hold n.mu.
func (n *nativeManager) updateJob(change func(*nativeItem)) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state.Job == nil {
		return errors.New("installation_not_found")
	}
	for i := range n.state.Job.Items {
		change(&n.state.Job.Items[i])
	}
	return n.saveLocked()
}

// cancelInstall ends the running installation and the waiting ones. Services
// that are ready stay.
func (n *nativeManager) cancelInstall() error {
	err := n.updateJob(func(item *nativeItem) {
		if item.State == "waiting" || item.State == "installing" {
			item.State = "cancelled"
		}
	})
	n.mu.Lock()
	if n.installer != nil {
		n.installer()
	}
	n.mu.Unlock()
	n.poke()
	return err
}

func (n *nativeManager) retryInstall(id string) error {
	found := false
	err := n.updateJob(func(item *nativeItem) {
		if item.ID == id && item.State == "failed" {
			found = true
			*item = nativeItem{ID: id, State: "waiting"}
		}
	})
	if err == nil && !found {
		return errors.New("installation_not_found")
	}
	n.poke()
	return err
}

// skipInstall gives up on a failed installation.
func (n *nativeManager) skipInstall(id string) error {
	found := false
	err := n.updateJob(func(item *nativeItem) {
		if item.ID == id && item.State == "failed" {
			found = true
			*item = nativeItem{ID: id, State: "skipped"}
		}
	})
	if err == nil && !found {
		return errors.New("installation_not_found")
	}
	n.poke()
	return err
}

// workOff installs one service after another until ctx ends.
func (n *nativeManager) workOff(ctx context.Context) {
	for ctx.Err() == nil {
		n.clearAbandoned()
		n.mu.Lock()
		id := ""
		var work context.Context
		var cancel context.CancelFunc
		if job := n.state.Job; job != nil {
			for i := range job.Items {
				// "installing" was interrupted by the end of this program.
				if item := &job.Items[i]; item.State == "waiting" || item.State == "installing" {
					id, item.State = item.ID, "installing"
					break
				}
			}
		}
		if id != "" {
			_ = n.saveLocked()
			work, cancel = context.WithCancel(ctx)
			n.installer = cancel
		}
		n.mu.Unlock()
		if id == "" {
			select {
			case <-ctx.Done():
			case <-n.wake:
			}
			continue
		}
		err := n.installOne(work, id)
		interrupted := work.Err() != nil
		cancel()
		n.mu.Lock()
		n.installer = nil
		n.mu.Unlock()
		if ctx.Err() != nil {
			return // continues with the next start
		}
		code, detail := "", ""
		if err != nil {
			code, detail, _ = strings.Cut(err.Error(), "\n")
		}
		_ = n.updateJob(func(item *nativeItem) {
			switch {
			case item.ID != id || item.State != "installing":
			case err == nil:
				*item = nativeItem{ID: id, State: "ready"}
			case interrupted:
				*item = nativeItem{ID: id, State: "cancelled"}
			default:
				*item = nativeItem{ID: id, State: "failed", Code: code, Detail: detail}
			}
		})
	}
}

// clearAbandoned removes what cancelled and skipped installations left, but
// not the data of a service that was installed before.
func (n *nativeManager) clearAbandoned() {
	n.mu.Lock()
	keep, gone := map[string]bool{}, []string{}
	unfinished := false
	if n.state.Job != nil {
		for _, item := range n.state.Job.Items {
			if item.State == "waiting" || item.State == "installing" || item.State == "failed" {
				keep[item.ID], unfinished = true, true
			}
		}
	}
	for id, s := range n.state.Services {
		if !s.Installed && !s.Removed && !keep[id] {
			gone = append(gone, id)
		}
	}
	n.mu.Unlock()
	for _, id := range gone {
		u := n.units[id]
		u.op.Lock()
		n.halt(id)
		_ = os.RemoveAll(filepath.Join(n.serviceDir(id), "app"))
		kept := exists(n.keptMarker(id))
		if !kept {
			_ = os.RemoveAll(n.serviceDir(id))
		}
		n.mu.Lock()
		if kept {
			n.state.Services[id].Removed = true
		} else {
			delete(n.state.Services, id)
		}
		_ = n.saveLocked()
		n.mu.Unlock()
		u.op.Unlock()
		n.phase(id, "stopped", "", "")
	}
	if !unfinished {
		_ = os.RemoveAll(n.downloads())
	}
}

func (n *nativeManager) downloads() string {
	return filepath.Join(n.store.dir, "services", "downloads")
}

// keptMarker exists while the data belongs to an earlier installation.
func (n *nativeManager) keptMarker(id string) string {
	return filepath.Join(n.serviceDir(id), "kept")
}

func (n *nativeManager) step(id, step string) {
	n.set(id, func(u *nativeUnit) {
		u.phase, u.step, u.code, u.detail = "installing", step, "", ""
		if step == "check" {
			u.loaded, u.total = 0, 0
		}
	})
}

func (n *nativeManager) installOne(ctx context.Context, id string) (err error) {
	u := n.units[id]
	u.op.Lock()
	defer u.op.Unlock()
	defer func() {
		if err != nil {
			n.halt(id)
			n.phase(id, "stopped", "", "")
		}
	}()
	n.step(id, "check")
	if code, detail := n.nativeProblem(id); code != "" {
		return errors.New(code + "\n" + detail)
	}
	version := n.releases[id].Version
	s, _ := n.service(id)
	if folder := s.Folder; folder != "" {
		if err := n.prepareFolder(folder); err != nil {
			return errors.New(err.Error() + "\n" + folder)
		}
		if err := requireSpace(folder, 512<<20); err != nil {
			return err
		}
	}
	n.step(id, "download")
	if err := n.fetchRelease(ctx, id); err != nil {
		return err
	}
	n.step(id, "configure")
	if err := n.change(id, func(s *nativeService) { s.Version = version }); err != nil {
		return err
	}
	n.step(id, "start")
	if err := n.launch(ctx, id); err != nil {
		return err
	}
	n.step(id, "register")
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := n.change(id, func(s *nativeService) { s.Installed = true }); err != nil {
		return err
	}
	_ = os.Remove(n.keptMarker(id))
	u.failures = 0
	n.watch(id)
	n.set(id, func(u *nativeUnit) { u.step = "" })
	n.phase(id, "running", "", "")
	return nil
}

// fetchRelease downloads and unpacks the pinned release of a service. A folder
// with programs.json is complete.
func (n *nativeManager) fetchRelease(ctx context.Context, id string) error {
	release := n.releases[id]
	packages := release.Platforms[n.platform]
	folder := filepath.Join(n.serviceDir(id), "app", release.Version)
	if exists(filepath.Join(folder, "programs.json")) {
		return nil
	}
	total := packagesSize(packages)
	n.set(id, func(u *nativeUnit) { u.loaded, u.total = 0, total })
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return diskError(err, "folder_not_writable")
	}
	if err := os.MkdirAll(n.downloads(), 0o700); err != nil {
		return diskError(err, "folder_not_writable")
	}
	if err := requireSpace(n.store.dir, 4*total+256<<20); err != nil {
		return err
	}
	programs, done := map[string]string{}, int64(0)
	for _, item := range packages {
		programs[item.Name] = item.Binary
		target := filepath.Join(folder, item.Name)
		if !exists(target) {
			file := filepath.Join(n.downloads(), item.SHA256)
			if err := fetchPackage(ctx, n.client, item, file, func(have int64) {
				n.set(id, func(u *nativeUnit) { u.loaded = done + have })
			}); err != nil {
				return err
			}
			partial := target + ".partial"
			if err := os.RemoveAll(partial); err != nil {
				return diskError(err, "folder_not_writable")
			}
			if err := os.Mkdir(partial, 0o755); err != nil {
				return diskError(err, "folder_not_writable")
			}
			if err := unpack(ctx, item, file, partial); err != nil {
				_ = os.RemoveAll(partial)
				return err
			}
			if err := os.Rename(partial, target); err != nil {
				return diskError(err, "folder_not_writable")
			}
			_ = os.Remove(file)
		}
		done += item.Size
		n.set(id, func(u *nativeUnit) { u.loaded = done })
	}
	raw, _ := json.Marshal(programs)
	if err := atomicBytes(filepath.Join(folder, "programs.json"), raw); err != nil {
		return diskError(err, "folder_not_writable")
	}
	return nil
}

/* ---- Updating ---- */

func (n *nativeManager) updateAvailable(s nativeService) bool {
	return s.Installed && !s.Removed && n.releases[s.ID].Version != s.Version && len(n.releases[s.ID].Platforms[n.platform]) > 0
}

// update installs the version this Connector knows. The data is copied first,
// and the previous version comes back if the new one does not work.
func (n *nativeManager) update(id string) error {
	s, ok := n.service(id)
	if !ok || !n.updateAvailable(s) {
		return errors.New("up_to_date")
	}
	return n.begin(id, "updating", false, func(ctx context.Context) error {
		data, backup := filepath.Join(n.serviceDir(id), "data"), n.backup(id)
		err := n.fetchRelease(ctx, id)
		if err == nil {
			err = requireSpace(n.store.dir, treeSize(data)+64<<20)
		}
		if err != nil {
			// The running version was not touched.
			n.set(id, func(u *nativeUnit) { u.notice = err.Error() })
			if len(n.units[id].children) > 0 {
				n.phase(id, "running", "", "")
			} else {
				n.phase(id, "stopped", "", "")
			}
			return nil
		}
		n.halt(id)
		_ = os.RemoveAll(backup + ".partial")
		if err = copyTree(ctx, data, backup+".partial"); err == nil {
			if err = os.RemoveAll(backup); err == nil {
				err = os.Rename(backup+".partial", backup)
			}
		}
		if err == nil {
			err = n.change(id, func(s *nativeService) { s.Previous, s.Version = s.Version, n.releases[id].Version })
		}
		if err == nil {
			err = n.launch(ctx, id)
		}
		if err == nil {
			err = n.change(id, func(s *nativeService) { s.Previous = "" })
		}
		if err != nil {
			n.halt(id)
			if ctx.Err() != nil {
				return ctx.Err() // recoverUpdate finishes it
			}
			if err := n.recoverUpdate(id); err != nil {
				return err
			}
			n.set(id, func(u *nativeUnit) { u.notice = "update_rolled_back" })
			if s.Stopped {
				n.phase(id, "stopped", "", "")
				return nil
			}
			return n.launchAndWatch(ctx, id)
		}
		n.dropOldVersions(id)
		n.set(id, func(u *nativeUnit) { u.notice = "updated" })
		if s.Stopped {
			n.halt(id)
			n.phase(id, "stopped", "", "")
			return nil
		}
		n.watch(id)
		n.phase(id, "running", "", "")
		return nil
	})
}

func (n *nativeManager) backup(id string) string {
	return filepath.Join(n.serviceDir(id), "data.backup")
}

// recoverUpdate goes back to the version before an update that did not finish.
func (n *nativeManager) recoverUpdate(id string) error {
	_ = os.RemoveAll(n.backup(id) + ".partial")
	s, _ := n.service(id)
	if s.Previous == "" {
		return nil
	}
	n.endLeftovers(id)
	data := filepath.Join(n.serviceDir(id), "data")
	if exists(n.backup(id)) {
		if err := os.RemoveAll(data); err != nil {
			return errors.New("folder_not_writable")
		}
		if err := os.Rename(n.backup(id), data); err != nil {
			return errors.New("folder_not_writable")
		}
	}
	return n.change(id, func(s *nativeService) { s.Version, s.Previous = s.Previous, "" })
}

func (n *nativeManager) dropOldVersions(id string) {
	_ = os.RemoveAll(n.backup(id))
	_ = os.RemoveAll(n.downloads())
	s, _ := n.service(id)
	folder := filepath.Join(n.serviceDir(id), "app")
	entries, _ := os.ReadDir(folder)
	for _, entry := range entries {
		if entry.Name() != s.Version {
			_ = os.RemoveAll(filepath.Join(folder, entry.Name()))
		}
	}
}

/* ---- Removing ---- */

// uninstall removes the programs. The settings stay for a later installation
// unless deleteData is set; the user's files always stay.
func (n *nativeManager) uninstall(id string, deleteData bool) error {
	return n.begin(id, "uninstalling", true, func(ctx context.Context) error {
		n.halt(id)
		folder := n.serviceDir(id)
		// The record changes first, so an interruption cannot leave a service
		// that is started without its programs.
		if err := n.change(id, func(s *nativeService) { s.Removed = true }); err != nil {
			return err
		}
		_ = os.WriteFile(n.keptMarker(id), nil, 0o600)
		remove := []string{filepath.Join(folder, "app"), filepath.Join(folder, "cache"), filepath.Join(folder, "logs"), n.backup(id)}
		if deleteData {
			remove = []string{folder}
		}
		for _, path := range remove {
			if err := removeAll(path); err != nil {
				_ = n.change(id, func(s *nativeService) { s.Removed, s.Stopped = false, true })
				return errors.New("folder_not_writable")
			}
		}
		n.mu.Lock()
		if deleteData {
			delete(n.state.Services, id)
		}
		if job := n.state.Job; job != nil {
			job.Items = slices.DeleteFunc(job.Items, func(item nativeItem) bool { return item.ID == id })
			if len(job.Items) == 0 {
				n.state.Job = nil
			}
		}
		err := n.saveLocked()
		n.mu.Unlock()
		if err != nil {
			return err
		}
		n.phase(id, "stopped", "", "")
		return nil
	})
}

// removeAll tries again for a moment: Windows keeps files of a program that
// just ended, and a program may still be writing its last ones.
func removeAll(path string) error {
	var err error
	for range 10 {
		if err = os.RemoveAll(path); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return err
}
