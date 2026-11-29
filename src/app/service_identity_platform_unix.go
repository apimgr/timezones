//go:build darwin || freebsd

package app

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/timezones/src/paths"
	"golang.org/x/sys/unix"
)

type serviceIdentityOwnership struct {
	UserCreated              bool `json:"user_created"`
	GroupCreated             bool `json:"group_created"`
	UserID                   int  `json:"user_id,omitempty"`
	GroupID                  int  `json:"group_id,omitempty"`
	LegacyMigrationCompleted bool `json:"legacy_migration_completed,omitempty"`
}

var serviceIdentityMarkerPath = paths.ServiceIdentityMarkerPath

var platformReservedIDs = map[int]bool{65534: true, 999: true, 998: true, 997: true, 996: true, 995: true, 994: true, 993: true, 992: true, 991: true, 990: true, 989: true, 988: true, 987: true, 986: true, 985: true, 984: true, 983: true, 982: true, 981: true, 980: true, 101: true, 102: true, 103: true, 104: true, 105: true, 106: true, 107: true, 108: true, 109: true, 110: true, 170: true, 171: true, 172: true, 173: true, 174: true, 175: true, 176: true, 177: true, 178: true, 179: true}

func prepareServiceIdentity(directories []string, backupDir, homeDir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	name := strings.ToLower(paths.ProjectName)
	if name == "" || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("invalid service account name %q", name)
	}
	ownership, err := readServiceIdentityOwnership()
	if err != nil {
		return err
	}
	group, err := user.LookupGroup(name)
	if err != nil {
		if _, unknown := err.(user.UnknownGroupError); !unknown {
			return fmt.Errorf("look up service group %q: %w", name, err)
		}
		min, max := 200, 899
		if platformIsDarwin {
			max = 399
		}
		id, findErr := findPlatformID(min, max)
		if findErr != nil {
			return findErr
		}
		ownership.GroupCreated, ownership.GroupID = true, id
		if err := writeServiceIdentityOwnership(ownership); err != nil {
			return err
		}
		if err := createPlatformGroup(name, id); err != nil {
			return err
		}
		group, err = user.LookupGroup(name)
		if err != nil {
			return fmt.Errorf("lookup service group %q: %w", name, err)
		}
	}
	account, err := user.Lookup(name)
	if err != nil {
		if _, unknown := err.(user.UnknownUserError); !unknown {
			return fmt.Errorf("look up service user %q: %w", name, err)
		}
		gid, parseErr := strconv.Atoi(group.Gid)
		maxID := 899
		if platformIsDarwin {
			maxID = 399
		}
		if parseErr != nil || gid < 200 || gid > maxID || platformReservedIDs[gid] {
			return fmt.Errorf("cannot create service user %q with unsafe existing group ID %q", name, group.Gid)
		}
		if _, lookupErr := user.LookupId(strconv.Itoa(gid)); lookupErr == nil {
			return fmt.Errorf("cannot create service user %q: matching UID %d is already in use", name, gid)
		} else if _, unknown := lookupErr.(user.UnknownUserIdError); !unknown {
			return fmt.Errorf("check matching UID %d availability: %w", gid, lookupErr)
		}
		ownership.UserCreated, ownership.UserID = true, gid
		if err := writeServiceIdentityOwnership(ownership); err != nil {
			return err
		}
		if err := createPlatformUser(name, gid, homeDir); err != nil {
			return err
		}
		account, err = user.Lookup(name)
		if err != nil {
			return fmt.Errorf("lookup service user %q: %w", name, err)
		}
	}
	if err := validatePlatformAccount(name, account, group); err != nil {
		return err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return fmt.Errorf("parse service user id: %w", err)
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return fmt.Errorf("parse service group id: %w", err)
	}
	if err := migrateLegacyDarwinOnce(&ownership, name, uid, gid, directories); err != nil {
		return err
	}
	privateDirs := []string{filepath.Join(directories[0], "security"), filepath.Join(directories[0], "ssl"), filepath.Join(directories[0], "tor"), filepath.Join(directories[1], "security"), filepath.Join(directories[1], "tor"), filepath.Join(directories[1], "tor", "site"), filepath.Join(directories[1], "i2p")}
	for _, directory := range privateDirs {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return fmt.Errorf("create private service directory %s: %w", directory, err)
		}
		if err := os.Chmod(directory, 0700); err != nil {
			return fmt.Errorf("secure private service directory %s: %w", directory, err)
		}
	}
	for _, directory := range directories {
		if err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return os.Lchown(path, uid, gid)
			}
			return os.Chown(path, uid, gid)
		}); err != nil {
			return fmt.Errorf("set service ownership for %s: %w", directory, err)
		}
	}
	if backupDir != "" {
		if err := os.Chown(backupDir, uid, gid); err != nil {
			fmt.Fprintf(os.Stderr, "WARN: unable to set backup directory ownership path=%s: %v\n", backupDir, err)
		}
	}
	return nil
}

func dropToServiceIdentity(directories []string, backupDir, homeDir, auditGroup string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	name := strings.ToLower(paths.ProjectName)
	if name == "" || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("invalid service account name %q", name)
	}
	ownership, err := readServiceIdentityOwnership()
	if err != nil {
		return err
	}
	group, ge := user.LookupGroup(name)
	if ge != nil {
		if _, unknown := ge.(user.UnknownGroupError); !unknown {
			return fmt.Errorf("look up service group %q: %w", name, ge)
		}
		min, max := 200, 899
		if platformIsDarwin {
			max = 399
		}
		id, e := findPlatformID(min, max)
		if e != nil {
			return e
		}
		ownership.GroupCreated = true
		ownership.GroupID = id
		if e = writeServiceIdentityOwnership(ownership); e != nil {
			return e
		}
		if e = createPlatformGroup(name, id); e != nil {
			return e
		}
		group, ge = user.LookupGroup(name)
		if ge != nil {
			return fmt.Errorf("lookup service group %q: %w", name, ge)
		}
	}
	account, ue := user.Lookup(name)
	if ue != nil {
		if _, unknown := ue.(user.UnknownUserError); !unknown {
			return fmt.Errorf("look up service user %q: %w", name, ue)
		}
		gid, e := strconv.Atoi(group.Gid)
		maxID := 899
		if platformIsDarwin {
			maxID = 399
		}
		if e != nil || gid < 200 || gid > maxID || platformReservedIDs[gid] {
			return fmt.Errorf("cannot create service user %q with unsafe existing group ID %q", name, group.Gid)
		}
		if _, e = user.LookupId(strconv.Itoa(gid)); e == nil {
			return fmt.Errorf("cannot create service user %q: matching UID %d is already in use", name, gid)
		} else if _, unknown := e.(user.UnknownUserIdError); !unknown {
			return fmt.Errorf("check matching UID %d availability: %w", gid, e)
		}
		ownership.UserCreated = true
		ownership.UserID = gid
		if e = writeServiceIdentityOwnership(ownership); e != nil {
			return e
		}
		if e = createPlatformUser(name, gid, homeDir); e != nil {
			return e
		}
		account, ue = user.Lookup(name)
		if ue != nil {
			return fmt.Errorf("lookup service user %q: %w", name, ue)
		}
	}
	if err := validatePlatformAccount(name, account, group); err != nil {
		return err
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(group.Gid)
	if err := migrateLegacyDarwinOnce(&ownership, name, uid, gid, directories); err != nil {
		return err
	}
	privateDirectories := []string{filepath.Join(directories[0], "security"), filepath.Join(directories[0], "ssl"), filepath.Join(directories[0], "tor"), filepath.Join(directories[1], "security"), filepath.Join(directories[1], "tor"), filepath.Join(directories[1], "tor", "site"), filepath.Join(directories[1], "i2p")}
	for _, dir := range privateDirectories {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("create private service directory %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("secure private service directory %s: %w", dir, err)
		}
	}
	for _, dir := range directories {
		if err := os.Chown(dir, uid, gid); err != nil {
			return fmt.Errorf("set service ownership for %s: %w", dir, err)
		}
		if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, w error) error {
			if w != nil {
				return w
			}
			if e.Type()&os.ModeSymlink != 0 {
				return os.Lchown(p, uid, gid)
			}
			return os.Chown(p, uid, gid)
		}); err != nil {
			return fmt.Errorf("set service ownership for %s: %w", dir, err)
		}
	}
	if len(directories) >= 4 {
		if err := setAuditLogOwnership(directories[3], auditGroup, uid, gid); err != nil {
			return fmt.Errorf("set audit log ownership: %w", err)
		}
	}
	if backupDir != "" {
		if err := os.Chown(backupDir, uid, gid); err != nil {
			fmt.Fprintf(os.Stderr, "WARN: unable to set backup directory ownership path=%s: %v\n", backupDir, err)
		}
	}
	if err := unix.Setgroups([]int{}); err != nil {
		return fmt.Errorf("clear supplementary groups: %w", err)
	}
	if err := unix.Setgid(gid); err != nil {
		return fmt.Errorf("drop service group privileges: %w", err)
	}
	if err := unix.Setuid(uid); err != nil {
		return fmt.Errorf("drop service user privileges: %w", err)
	}
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		return fmt.Errorf("service privilege drop did not change the effective uid")
	}
	_ = os.Setenv("HOME", homeDir)
	_ = os.Setenv("USER", name)
	_ = os.Setenv("LOGNAME", name)
	return nil
}

func migrateLegacyDarwinOnce(ownership *serviceIdentityOwnership, name string, uid, gid int, directories []string) error {
	if !platformIsDarwin || ownership.LegacyMigrationCompleted {
		return nil
	}
	migrated, err := migrateLegacyDarwinIdentity(name, uid, gid, directories)
	if err != nil {
		return err
	}
	if !migrated {
		return nil
	}
	ownership.LegacyMigrationCompleted = true
	if err := writeServiceIdentityOwnership(*ownership); err != nil {
		return fmt.Errorf("record legacy service identity migration: %w", err)
	}
	return nil
}

func findPlatformID(min, max int) (int, error) {
	for id := max; id >= min; id-- {
		if platformReservedIDs[id] {
			continue
		}
		if _, e := user.LookupId(strconv.Itoa(id)); e == nil {
			continue
		} else if _, unknown := e.(user.UnknownUserIdError); !unknown {
			return 0, fmt.Errorf("check UID %d availability: %w", id, e)
		}
		if _, e := user.LookupGroupId(strconv.Itoa(id)); e == nil {
			continue
		} else if _, unknown := e.(user.UnknownGroupIdError); !unknown {
			return 0, fmt.Errorf("check GID %d availability: %w", id, e)
		}
		return id, nil
	}
	return 0, fmt.Errorf("no available UID/GID in safe range %d-%d", min, max)
}

func createPlatformGroup(name string, id int) error {
	for _, command := range platformGroupCommands(name, id) {
		out, err := exec.Command(command[0], command[1:]...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("create service group %q: %w: %s", name, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func createPlatformUser(name string, id int, home string) error {
	for _, command := range platformUserCommands(name, id, home) {
		out, err := exec.Command(command[0], command[1:]...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("create service user %q: %w: %s", name, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func platformGroupCommands(name string, id int) [][]string {
	if platformIsDarwin {
		return [][]string{{"dscl", ".", "-create", "/Groups/" + name}, {"dscl", ".", "-create", "/Groups/" + name, "PrimaryGroupID", strconv.Itoa(id)}, {"dscl", ".", "-create", "/Groups/" + name, "Password", "*"}}
	}
	return [][]string{{"pw", "groupadd", "-n", name, "-g", strconv.Itoa(id)}}
}

func platformUserCommands(name string, id int, home string) [][]string {
	if platformIsDarwin {
		return [][]string{{"dscl", ".", "-create", "/Users/" + name}, {"dscl", ".", "-create", "/Users/" + name, "UniqueID", strconv.Itoa(id)}, {"dscl", ".", "-create", "/Users/" + name, "PrimaryGroupID", strconv.Itoa(id)}, {"dscl", ".", "-create", "/Users/" + name, "UserShell", "/usr/bin/false"}, {"dscl", ".", "-create", "/Users/" + name, "RealName", name + " service account"}, {"dscl", ".", "-create", "/Users/" + name, "NFSHomeDirectory", home}, {"dscl", ".", "-create", "/Users/" + name, "Password", "*"}, {"dscl", ".", "-create", "/Users/" + name, "IsHidden", "1"}}
	}
	return [][]string{{"pw", "useradd", "-n", name, "-u", strconv.Itoa(id), "-g", strconv.Itoa(id), "-d", home, "-s", "/usr/sbin/nologin", "-c", name + " service account"}}
}

func validatePlatformAccount(name string, a *user.User, g *user.Group) error {
	uid, e1 := strconv.Atoi(a.Uid)
	gid, e2 := strconv.Atoi(a.Gid)
	groupID, e3 := strconv.Atoi(g.Gid)
	if e1 != nil || e2 != nil || e3 != nil || uid < 1 || uid > 999 || gid < 1 || gid > 999 || groupID < 1 || groupID > 999 || gid != groupID {
		return fmt.Errorf("existing service account %q must have a system UID and matching non-root primary group", name)
	}
	var shell string
	if platformIsDarwin {
		out, e := exec.Command("dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
		if e != nil {
			return fmt.Errorf("validate service account shell for %q: %w", name, e)
		}
		f := strings.Fields(string(out))
		if len(f) > 1 {
			shell = f[1]
		}
	} else {
		out, e := exec.Command("pw", "usershow", name, "-7").Output()
		if e != nil {
			return fmt.Errorf("validate service account shell for %q: %w", name, e)
		}
		f := strings.Split(strings.TrimSpace(string(out)), ":")
		if len(f) > 9 {
			shell = f[9]
		}
	}
	if shell != "/sbin/nologin" && shell != "/usr/sbin/nologin" && shell != "/bin/false" && shell != "/usr/bin/false" {
		return fmt.Errorf("existing service account %q has a login-capable or unknown shell", name)
	}
	return nil
}

func readServiceIdentityOwnership() (serviceIdentityOwnership, error) {
	var o serviceIdentityOwnership
	p := serviceIdentityMarkerPath()
	if e := verifyPlatformMarkerDirectory(filepath.Dir(p)); e != nil {
		return o, e
	}
	b, e := os.ReadFile(p)
	if os.IsNotExist(e) {
		return o, nil
	}
	if e != nil {
		return o, fmt.Errorf("read service identity marker: %w", e)
	}
	i, e := os.Lstat(p)
	if e != nil {
		return o, e
	}
	if !i.Mode().IsRegular() || i.Mode().Perm() != 0600 {
		return o, fmt.Errorf("service identity marker must be a regular mode 0600 file")
	}
	if e = json.Unmarshal(b, &o); e != nil {
		return serviceIdentityOwnership{}, e
	}
	return o, nil
}
func writeServiceIdentityOwnership(o serviceIdentityOwnership) error {
	p := serviceIdentityMarkerPath()
	d := filepath.Dir(p)
	if e := os.MkdirAll(d, 0755); e != nil {
		return e
	}
	if e := verifyPlatformMarkerDirectory(d); e != nil {
		return e
	}
	f, e := os.CreateTemp(d, ".service-identity-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if e = f.Chmod(0600); e != nil {
		f.Close()
		return e
	}
	b, e := json.Marshal(o)
	if e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(tmp, p)
}
func verifyPlatformMarkerDirectory(d string) error {
	i, e := os.Lstat(d)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return fmt.Errorf("inspect service identity marker directory: %w", e)
	}
	if !i.IsDir() || i.Mode()&os.ModeSymlink != 0 || i.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("service identity marker directory must be non-writable")
	}
	var st unix.Stat_t
	if e = unix.Stat(d, &st); e != nil {
		return e
	}
	if st.Uid != 0 {
		return fmt.Errorf("service identity marker directory must be owned by root")
	}
	return nil
}
