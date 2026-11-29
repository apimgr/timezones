//go:build linux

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
		id, findErr := findAvailableServiceID(200, 899)
		if findErr != nil {
			return findErr
		}
		ownership.GroupCreated, ownership.GroupID = true, id
		if err := writeServiceIdentityOwnership(ownership); err != nil {
			return err
		}
		if err := createServiceGroup(name, id); err != nil {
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
		if parseErr != nil || gid < 200 || gid > 899 || reservedServiceIDs[gid] {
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
		if err := createServiceUser(name, group.Gid, homeDir); err != nil {
			return err
		}
		account, err = user.Lookup(name)
		if err != nil {
			return fmt.Errorf("lookup service user %q: %w", name, err)
		}
	}
	if err := validateServiceAccount(name, account, group); err != nil {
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
	accountGID, err := strconv.Atoi(account.Gid)
	if err != nil || accountGID != gid {
		return fmt.Errorf("service user %q must use its matching %q group", name, name)
	}
	privateDirs := []string{
		filepath.Join(directories[0], "security"), filepath.Join(directories[0], "ssl"), filepath.Join(directories[0], "tor"),
		filepath.Join(directories[1], "security"), filepath.Join(directories[1], "tor"), filepath.Join(directories[1], "tor", "site"),
		filepath.Join(directories[1], "i2p"),
	}
	for _, directory := range privateDirs {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return fmt.Errorf("create private service directory %s: %w", directory, err)
		}
		if err := os.Chmod(directory, 0700); err != nil {
			return fmt.Errorf("secure private service directory %s: %w", directory, err)
		}
	}
	for _, directory := range directories {
		if err := chownTree(directory, uid, gid); err != nil {
			return fmt.Errorf("set service ownership for %s: %w", directory, err)
		}
	}
	if backupDir != "" {
		if err := os.Chown(backupDir, uid, gid); err != nil {
			logBackupOwnershipFailure(backupDir, err)
		}
	}
	return nil
}

func dropToServiceIdentity(directories []string, backupDir, homeDir, auditGroup string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	ownership, err := readServiceIdentityOwnership()
	if err != nil {
		return err
	}
	name := strings.ToLower(paths.ProjectName)
	if name == "" || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("invalid service account name %q", name)
	}
	serviceGroup, err := user.LookupGroup(name)
	if err != nil {
		if _, unknown := err.(user.UnknownGroupError); !unknown {
			return fmt.Errorf("look up service group %q: %w", name, err)
		}
		id, findErr := findAvailableServiceID(200, 899)
		if findErr != nil {
			return findErr
		}
		ownership.GroupCreated = true
		ownership.GroupID = id
		if err := writeServiceIdentityOwnership(ownership); err != nil {
			return err
		}
		if err := createServiceGroup(name, id); err != nil {
			return err
		}
		serviceGroup, err = user.LookupGroup(name)
		if err != nil {
			return fmt.Errorf("lookup service group %q: %w", name, err)
		}
	}
	serviceUser, err := user.Lookup(name)
	if err != nil {
		if _, unknown := err.(user.UnknownUserError); !unknown {
			return fmt.Errorf("look up service user %q: %w", name, err)
		}
		groupID, parseErr := strconv.Atoi(serviceGroup.Gid)
		if parseErr != nil || groupID < 200 || groupID > 899 || reservedServiceIDs[groupID] {
			return fmt.Errorf("cannot create service user %q with unsafe existing group ID %q", name, serviceGroup.Gid)
		}
		if _, lookupErr := user.LookupId(strconv.Itoa(groupID)); lookupErr == nil {
			return fmt.Errorf("cannot create service user %q: matching UID %d is already in use", name, groupID)
		} else if _, unknown := lookupErr.(user.UnknownUserIdError); !unknown {
			return fmt.Errorf("check matching UID %d availability: %w", groupID, lookupErr)
		}
		ownership.UserCreated = true
		ownership.UserID = groupID
		if err := writeServiceIdentityOwnership(ownership); err != nil {
			return err
		}
		if err := createServiceUser(name, serviceGroup.Gid, homeDir); err != nil {
			return err
		}
		serviceUser, err = user.Lookup(name)
		if err != nil {
			return fmt.Errorf("lookup service user %q: %w", name, err)
		}
	}
	if err := validateServiceAccount(name, serviceUser, serviceGroup); err != nil {
		return err
	}
	uid, err := strconv.Atoi(serviceUser.Uid)
	if err != nil {
		return fmt.Errorf("parse service user id: %w", err)
	}
	gid, err := strconv.Atoi(serviceGroup.Gid)
	if err != nil {
		return fmt.Errorf("parse service group id: %w", err)
	}
	userGID, err := strconv.Atoi(serviceUser.Gid)
	if err != nil || userGID != gid {
		return fmt.Errorf("service user %q must use its matching %q group", name, name)
	}
	privateDirectories := []string{
		filepath.Join(directories[0], "security"), filepath.Join(directories[0], "ssl"), filepath.Join(directories[0], "tor"),
		filepath.Join(directories[1], "security"), filepath.Join(directories[1], "tor"), filepath.Join(directories[1], "tor", "site"),
		filepath.Join(directories[1], "i2p"),
	}
	for _, directory := range privateDirectories {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return fmt.Errorf("create private service directory %s: %w", directory, err)
		}
		if err := os.Chmod(directory, 0700); err != nil {
			return fmt.Errorf("secure private service directory %s: %w", directory, err)
		}
	}
	for _, directory := range directories {
		if err := chownTree(directory, uid, gid); err != nil {
			return fmt.Errorf("set service ownership for %s: %w", directory, err)
		}
	}
	if len(directories) >= 4 {
		if err := setAuditLogOwnership(directories[3], auditGroup, uid, gid); err != nil {
			return fmt.Errorf("set audit log ownership: %w", err)
		}
	}
	if backupDir != "" {
		if err := os.Chown(backupDir, uid, gid); err != nil {
			logBackupOwnershipFailure(backupDir, err)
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
	if os.Geteuid() == 0 || os.Getuid() == 0 {
		return fmt.Errorf("service privilege drop did not change the effective uid")
	}
	_ = os.Setenv("HOME", homeDir)
	_ = os.Setenv("USER", name)
	_ = os.Setenv("LOGNAME", name)
	return nil
}

func readServiceIdentityOwnership() (serviceIdentityOwnership, error) {
	var ownership serviceIdentityOwnership
	marker := serviceIdentityMarkerPath()
	if err := verifyServiceIdentityMarkerDirectory(filepath.Dir(marker)); err != nil {
		return ownership, err
	}
	data, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return ownership, nil
	}
	if err != nil {
		return ownership, fmt.Errorf("read service identity marker: %w", err)
	}
	info, err := os.Lstat(marker)
	if err != nil {
		return ownership, fmt.Errorf("inspect service identity marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return ownership, fmt.Errorf("service identity marker must be a regular mode 0600 file")
	}
	if err := json.Unmarshal(data, &ownership); err != nil {
		return serviceIdentityOwnership{}, fmt.Errorf("parse service identity marker: %w", err)
	}
	return ownership, nil
}

func writeServiceIdentityOwnership(ownership serviceIdentityOwnership) error {
	marker := serviceIdentityMarkerPath()
	directory := filepath.Dir(marker)
	if err := os.MkdirAll(directory, 0755); err != nil {
		return fmt.Errorf("create service identity marker directory: %w", err)
	}
	if err := verifyServiceIdentityMarkerDirectory(directory); err != nil {
		return err
	}
	data, err := json.Marshal(ownership)
	if err != nil {
		return fmt.Errorf("encode service identity marker: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".service-identity-*")
	if err != nil {
		return fmt.Errorf("create service identity marker: %w", err)
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("secure service identity marker: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write service identity marker: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync service identity marker: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close service identity marker: %w", err)
	}
	if err := os.Rename(name, marker); err != nil {
		return fmt.Errorf("install service identity marker: %w", err)
	}
	return nil
}

func verifyServiceIdentityMarkerDirectory(directory string) error {
	info, err := os.Lstat(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect service identity marker directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("service identity marker directory must be a non-writable directory")
	}
	var stat unix.Stat_t
	if err := unix.Stat(directory, &stat); err != nil {
		return fmt.Errorf("inspect service identity marker directory owner: %w", err)
	}
	if stat.Uid != 0 {
		return fmt.Errorf("service identity marker directory must be owned by root")
	}
	return nil
}

var reservedServiceIDs = map[int]bool{65534: true, 999: true, 998: true, 997: true, 996: true, 995: true, 994: true, 993: true, 992: true, 991: true, 990: true, 989: true, 988: true, 987: true, 986: true, 985: true, 984: true, 983: true, 982: true, 981: true, 980: true, 101: true, 102: true, 103: true, 104: true, 105: true, 106: true, 107: true, 108: true, 109: true, 110: true, 170: true, 171: true, 172: true, 173: true, 174: true, 175: true, 176: true, 177: true, 178: true, 179: true}

func findAvailableServiceID(min, max int) (int, error) {
	return selectAvailableServiceID(min, max, func(id int) (bool, error) {
		_, err := user.LookupId(strconv.Itoa(id))
		if err == nil {
			return true, nil
		}
		if _, unknown := err.(user.UnknownUserIdError); unknown {
			return false, nil
		}
		return false, err
	}, func(id int) (bool, error) {
		_, err := user.LookupGroupId(strconv.Itoa(id))
		if err == nil {
			return true, nil
		}
		if _, unknown := err.(user.UnknownGroupIdError); unknown {
			return false, nil
		}
		return false, err
	})
}

func selectAvailableServiceID(min, max int, uidUsed, gidUsed func(int) (bool, error)) (int, error) {
	for id := max; id >= min; id-- {
		if reservedServiceIDs[id] {
			continue
		}
		used, err := uidUsed(id)
		if err != nil {
			return 0, fmt.Errorf("check UID %d availability: %w", id, err)
		}
		if used {
			continue
		}
		used, err = gidUsed(id)
		if err != nil {
			return 0, fmt.Errorf("check GID %d availability: %w", id, err)
		}
		if used {
			continue
		}
		return id, nil
	}
	return 0, fmt.Errorf("no available UID/GID in safe range %d-%d", min, max)
}

func validServiceAccountShell(shell string) bool {
	return shell == "/sbin/nologin" || shell == "/usr/sbin/nologin" || shell == "/bin/false" || shell == "/usr/bin/false"
}

func validateServiceAccount(name string, account *user.User, group *user.Group) error {
	uid, e1 := strconv.Atoi(account.Uid)
	gid, e2 := strconv.Atoi(account.Gid)
	groupID, e3 := strconv.Atoi(group.Gid)
	if e1 != nil || e2 != nil || e3 != nil || uid < 1 || uid > 999 || gid < 1 || gid > 999 || groupID < 1 || groupID > 999 || gid != groupID {
		return fmt.Errorf("existing service account %q must have a system UID and matching non-root primary group", name)
	}
	passwd, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return fmt.Errorf("read passwd entries while validating service account %q: %w", name, err)
	}
	var shell string
	for _, line := range strings.Split(string(passwd), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) >= 7 && fields[0] == name {
			shell = fields[6]
			break
		}
	}
	if !validServiceAccountShell(shell) {
		return fmt.Errorf("existing service account %q has a login-capable or unknown shell", name)
	}
	return nil
}

func createServiceGroup(name string, id int) error {
	if binary, err := exec.LookPath("groupadd"); err == nil {
		if output, err := exec.Command(binary, systemGroupArgs(name, id)...).CombinedOutput(); err != nil {
			return fmt.Errorf("create service group %q: %w: %s", name, err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	binary, err := exec.LookPath("addgroup")
	if err != nil {
		return fmt.Errorf("create service group %q: groupadd or addgroup is required", name)
	}
	if output, err := exec.Command(binary, busyboxGroupArgs(name, id)...).CombinedOutput(); err != nil {
		return fmt.Errorf("create service group %q: %w: %s", name, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func createServiceUser(name, gid, homeDir string) error {
	if binary, err := exec.LookPath("useradd"); err == nil {
		args := systemUserArgs(name, gid, homeDir)
		if output, err := exec.Command(binary, args...).CombinedOutput(); err != nil {
			return fmt.Errorf("create service user %q: %w: %s", name, err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	binary, err := exec.LookPath("adduser")
	if err != nil {
		return fmt.Errorf("create service user %q: useradd or adduser is required", name)
	}
	args := busyboxUserArgs(name, gid, homeDir)
	if output, err := exec.Command(binary, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("create service user %q: %w: %s", name, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func systemGroupArgs(name string, id int) []string {
	return []string{"--system", "--gid", strconv.Itoa(id), name}
}
func busyboxGroupArgs(name string, id int) []string {
	return []string{"-S", "-g", strconv.Itoa(id), name}
}
func systemUserArgs(name, gid, home string) []string {
	return []string{"--system", "--uid", gid, "--no-create-home", "--home-dir", home, "--gid", gid, "--shell", "/sbin/nologin", "--comment", name + " service account", name}
}
func busyboxUserArgs(name, gid, home string) []string {
	return []string{"-S", "-D", "-H", "-u", gid, "-h", home, "-G", name, "-s", "/sbin/nologin", "-g", name + " service account", name}
}

func chownTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return os.Lchown(path, uid, gid)
		}
		return os.Chown(path, uid, gid)
	})
}

func logBackupOwnershipFailure(path string, err error) {
	info, statErr := os.Stat(path)
	if statErr == nil {
		fmt.Fprintf(os.Stderr, "WARN: unable to set backup directory ownership path=%s owner=%v mode=%#o: %v\n", path, info.Sys(), info.Mode().Perm(), err)
		return
	}
	fmt.Fprintf(os.Stderr, "WARN: unable to set backup directory ownership path=%s: %v\n", path, err)
}
