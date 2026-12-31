package microvm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Store owns the per-user directory containing microvm instance state.
type Store struct {
	Root string
}

// DefaultStore returns the per-user runtime store, falling back to per-user
// state when the platform has no runtime directory.
func DefaultStore() (*Store, error) {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return &Store{Root: filepath.Join(dir, "bsb", "microvm")}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("microvm: locate user state directory: %w", err)
	}
	return &Store{Root: filepath.Join(home, ".local", "state", "bsb", "microvm")}, nil
}

// NewStore returns a store rooted at root. Tests use a temporary root.
func NewStore(root string) *Store { return &Store{Root: root} }

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsRune(name, os.PathSeparator)
}

func (s *Store) Dir(name string) (string, error) {
	if !validName(name) {
		return "", fmt.Errorf("microvm: invalid instance name %q", name)
	}
	return filepath.Join(s.Root, name), nil
}

func (s *Store) path(name string) (string, error) {
	dir, err := s.Dir(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "instance.json"), nil
}

func (s *Store) Create(instance Instance) error {
	dir, err := s.Dir(instance.Name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return fmt.Errorf("microvm: create state root: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("microvm: create instance state: %w", err)
	}
	instance.Dir = dir
	if err := s.Save(instance); err != nil {
		if cleanupErr := s.Delete(instance.Name); cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
		return err
	}
	return nil
}

// Save atomically replaces instance.json without following a symlink at the
// destination. The caller must already have created the instance directory.
func (s *Store) Save(instance Instance) error {
	path, err := s.path(instance.Name)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err != nil {
		return fmt.Errorf("microvm: inspect instance state: %w", err)
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("microvm: instance state is not a real directory")
	}
	data, err := json.Marshal(instance)
	if err != nil {
		return fmt.Errorf("microvm: encode instance state: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".instance-*.json")
	if err != nil {
		return fmt.Errorf("microvm: create temporary state: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("microvm: protect instance state: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("microvm: write instance state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("microvm: close instance state: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("microvm: replace instance state: %w", err)
	}
	return nil
}

func (s *Store) Load(name string) (Instance, error) {
	path, err := s.path(name)
	if err != nil {
		return Instance{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Instance{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return Instance{}, fmt.Errorf("microvm: inspect instance %s: %w", name, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Instance{}, fmt.Errorf("microvm: instance state for %s is not a regular file", name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Instance{}, fmt.Errorf("microvm: read instance %s: %w", name, err)
	}
	var instance Instance
	if err := json.Unmarshal(data, &instance); err != nil {
		return Instance{}, fmt.Errorf("microvm: decode instance %s: %w", name, err)
	}
	if instance.Version != Version || instance.Name != name || instance.Box == "" {
		return Instance{}, fmt.Errorf("microvm: invalid instance state for %s", name)
	}
	instance.Dir = filepath.Dir(path)
	return instance, nil
}

// List returns all valid instances sorted by name. Malformed state is
// reported rather than silently treated as an unowned process.
func (s *Store) List() ([]Instance, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return []Instance{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("microvm: list state: %w", err)
	}
	instances := make([]Instance, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		instance, err := s.Load(entry.Name())
		if err != nil {
			return nil, err
		}
		instances = append(instances, instance)
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].Name < instances[j].Name })
	return instances, nil
}

// Find resolves an exact name or a unique dash-aligned suffix.
func (s *Store) Find(ref string) (Instance, error) {
	instances, err := s.List()
	if err != nil {
		return Instance{}, err
	}
	for _, instance := range instances {
		if instance.Name == ref {
			return instance, nil
		}
	}
	var matches []Instance
	for _, instance := range instances {
		if strings.HasSuffix(instance.Name, "-"+ref) {
			matches = append(matches, instance)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return Instance{}, fmt.Errorf("%w: %s", ErrAmbiguous, ref)
	}
	return Instance{}, fmt.Errorf("%w: %s", ErrNotFound, ref)
}

// Delete removes only the validated instance directory.
func (s *Store) Delete(name string) error {
	dir, err := s.Dir(name)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("microvm: refusing to remove symlinked instance state")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("microvm: inspect instance state: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("microvm: remove instance state: %w", err)
	}
	return nil
}
