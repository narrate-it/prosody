// Command enablemethods is the explicit operator action that advances an
// EXISTING company18 installation to the combined19 native-methods profile
// (identitybootstrap.EnableNativeMethods) under the installation's original
// custody: its persisted scope, recovery key set and organization capacity
// binding. It never installs fresh, regenerates keys, rotates credentials or
// repairs partial state; AMOS refuses any drift. It prints only non-secret
// receipts and records the native-methods receipt in installation.json.
//
// Run it once, before deploying a host composition that selects NativeMethods;
// host readiness fails closed while the combined19 schema is absent.
package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ajent-social/amos/operations/identitybootstrap"
	"github.com/ajent-social/amos/recovery/filestore"
	"github.com/ajent-social/amos/storage"
	"github.com/google/uuid"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "enablemethods:", err)
		os.Exit(1)
	}
}

type installation struct {
	Scope struct {
		InstallationID string `json:"installationId"`
		ApplicationID  string `json:"applicationId"`
		EnvironmentID  string `json:"environmentId"`
	} `json:"scope"`
	StoreID             string                       `json:"storeID"`
	StoreDir            string                       `json:"storeDir"`
	ActiveMaterialKeyID string                       `json:"activeMaterialKeyID"`
	MaterialKeys        map[string]map[string]string `json:"materialKeys"`
	RateKey             map[string]string            `json:"rateKey"`
	Database            string                       `json:"database"`
	RuntimeRole         string                       `json:"runtimeRole"`
}

func run() error {
	root := os.Getenv("PROSODY_PRIVATE")
	if root == "" {
		return errors.New("PROSODY_PRIVATE custody directory required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var inst installation
	if err := readJSON(filepath.Join(root, "db", "installation.json"), &inst); err != nil {
		return fmt.Errorf("installation metadata: %w", err)
	}
	var cust struct {
		Roles map[string]string `json:"roles"`
		Host  string            `json:"host"`
		Port  uint16            `json:"port"`
	}
	if err := readJSON(filepath.Join(root, "db", "roles.json"), &cust); err != nil {
		return err
	}
	var ssl struct {
		CA string `json:"ca_certificate"`
	}
	if err := readJSON(filepath.Join(root, "db", "ssl.json"), &ssl); err != nil {
		return err
	}
	ca, err := decodeCA(ssl.CA)
	if err != nil {
		return err
	}
	scope := filestore.Scope{
		InstallationID: uuid.MustParse(inst.Scope.InstallationID),
		ApplicationID:  uuid.MustParse(inst.Scope.ApplicationID),
		EnvironmentID:  uuid.MustParse(inst.Scope.EnvironmentID),
	}
	set, err := openKeys(inst, scope)
	if err != nil {
		return err
	}
	owner := storage.RuntimeConfig{
		Host: cust.Host, Port: cust.Port, Database: inst.Database,
		User: "prosody_owner", Password: cust.Roles["prosody_owner"],
		RootCAPEM: ca, StartupTimeout: 30 * time.Second,
		MaxOpenConns: 4, MaxIdleConns: 2, ConnMaxLifetime: 5 * time.Minute, ConnMaxIdleTime: time.Minute,
	}
	// The organization capacity binding is installation authority persisted at
	// install time; read it back rather than inventing a new identifier.
	capacity, err := persistedCapacity(ctx, owner)
	if err != nil {
		return err
	}
	cfg := identitybootstrap.Config{
		Database: owner, RuntimeRole: inst.RuntimeRole, FounderRole: "prosody_founder", LabelsRole: "prosody_labels",
		Scope: scope, OrganizationCapacityID: capacity, RecoveryKeys: set,
	}
	receipt, err := identitybootstrap.EnableNativeMethods(ctx, cfg)
	if err != nil {
		return fmt.Errorf("enable native methods: %w", err)
	}
	if err := recordReceipt(root, receipt); err != nil {
		return fmt.Errorf("record receipt (methods ARE enabled): %w", err)
	}
	fmt.Printf("native-methods %s state=%s created=%v\n", receipt.Operation, receipt.State, receipt.Created)
	fmt.Printf("requestSHA256=%s profileSHA256=%s\n", receipt.RequestSHA256, receipt.ProfileSHA256)
	return nil
}

func persistedCapacity(ctx context.Context, owner storage.RuntimeConfig) (uuid.UUID, error) {
	db, err := storage.OpenRuntime(ctx, owner)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("owner runtime open: %w", err)
	}
	defer func() { _ = db.Close() }()
	var id uuid.UUID
	err = db.WithTx(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM public.identity_organization_capacity`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		n := 0
		for rows.Next() {
			n++
			if n > 1 {
				return errors.New("organization capacity binding is not singular")
			}
			if err := rows.Scan(&id); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if n != 1 {
			return errors.New("organization capacity binding absent")
		}
		return nil
	})
	return id, err
}

func recordReceipt(root string, r identitybootstrap.Receipt) error {
	path := filepath.Join(root, "db", "installation.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var meta map[string]any
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	if _, exists := meta["nativeMethods"]; exists {
		return errors.New("installation.json already records a native-methods receipt")
	}
	backup := path + ".bak-" + time.Now().UTC().Format("20060102T150405Z")
	if err := os.WriteFile(backup, data, 0600); err != nil {
		return err
	}
	meta["nativeMethods"] = map[string]any{
		"operation": r.Operation, "state": r.State, "created": r.Created,
		"requestSHA256": r.RequestSHA256, "profileSHA256": r.ProfileSHA256,
	}
	out, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0600)
}

func openKeys(inst installation, scope filestore.Scope) (*filestore.NativeSet, error) {
	ref := func(m map[string]string) (filestore.Reference, error) {
		var hash [32]byte
		b, err := hex.DecodeString(m["versionSHA256"])
		if err != nil || len(b) != 32 {
			return filestore.Reference{}, errors.New("invalid key reference hash")
		}
		copy(hash[:], b)
		return filestore.Reference{StoreID: uuid.MustParse(m["storeId"]), EntryID: uuid.MustParse(m["entryId"]), VersionSHA256: hash}, nil
	}
	cfg := filestore.NativeConfig{Scope: scope, ActiveMaterialKeyID: inst.ActiveMaterialKeyID, MaterialKeys: make(map[string]filestore.Reference)}
	for id, m := range inst.MaterialKeys {
		r, err := ref(m)
		if err != nil {
			return nil, err
		}
		cfg.MaterialKeys[id] = r
	}
	rate, err := ref(inst.RateKey)
	if err != nil {
		return nil, err
	}
	cfg.RateKey = rate
	store, err := filestore.Open(filestore.StoreConfig{Directory: inst.StoreDir, StoreID: uuid.MustParse(inst.StoreID)})
	if err != nil {
		return nil, fmt.Errorf("open key store: %w", err)
	}
	set, err := store.Native(context.Background(), cfg)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("admit native set: %w", err)
	}
	// The store must outlive the admitted set; closure is owned by process exit.
	return set, nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func decodeCA(value string) ([]byte, error) {
	if decoded, err := base64.StdEncoding.DecodeString(value); err == nil {
		return decoded, nil
	}
	return []byte(value), nil
}
