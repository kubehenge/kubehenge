package provisioner

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	bolt "go.etcd.io/bbolt"
)

const etcdRevisionBump = 1_000_000_000

var (
	etcdKeyBucket         = []byte("key")
	etcdMetaBucket        = []byte("meta")
	etcdScheduledCompact  = []byte("scheduledCompactRev")
	errEtcdSnapshotNoRevs = errors.New("the snapshot holds no revision")
)

const etcdRevisionLen = 8 + 1 + 8

const snapshotFileMode = 0o600

func bumpedEtcdSnapshot(dir string, r io.Reader) (string, error) {
	return checkedEtcdSnapshot(dir, r, etcdRevisionBump)
}

func checkedEtcdSnapshot(dir string, r io.Reader, bump uint64) (string, error) {
	f, err := os.CreateTemp(dir, scratchSnapshotPattern)
	if err != nil {
		return "", fmt.Errorf("making room for the snapshot: %w", err)
	}
	path := f.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(path)
		}
	}()
	_, err = io.Copy(f, r)
	if err == nil {
		err = stripEtcdChecksum(f)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if err = checkEtcdDatabase(path); err != nil {
		return "", err
	}
	if bump > 0 {
		if err = bumpEtcdRevision(path, bump); err != nil {
			return "", err
		}
	}
	done = true
	return path, nil
}

// bbolt panics on some damaged pages, which this reports as the damage it is.
func checkEtcdDatabase(path string) (err error) {
	db, err := bolt.Open(path, snapshotFileMode, &bolt.Options{Timeout: time.Second, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("opening the snapshot as etcd's database: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("the snapshot's database is damaged: %v", p)
		}
		err = errors.Join(err, db.Close())
	}()
	err = db.View(func(tx *bolt.Tx) error {
		if tx.Bucket(etcdKeyBucket) == nil || tx.Bucket(etcdMetaBucket) == nil {
			return errors.New("the snapshot is no etcd database")
		}
		// Check reads in its own goroutine, so the channel is drained before View closes the transaction.
		var damage error
		for cerr := range tx.Check() {
			if damage == nil {
				damage = fmt.Errorf("the snapshot's database is damaged: %w", cerr)
			}
		}
		return damage
	})
	if err != nil {
		return fmt.Errorf("checking the snapshot: %w", err)
	}
	return nil
}

func stripEtcdChecksum(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("reading the snapshot: %w", err)
	}
	size := st.Size()
	if size%512 != sha256.Size {
		return nil
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("reading the snapshot: %w", err)
	}
	sum := sha256.New()
	if _, err = io.CopyN(sum, f, size-sha256.Size); err != nil {
		return fmt.Errorf("reading the snapshot: %w", err)
	}
	want := make([]byte, sha256.Size)
	if _, err = io.ReadFull(f, want); err != nil {
		return fmt.Errorf("reading the snapshot's checksum: %w", err)
	}
	if !bytes.Equal(sum.Sum(nil), want) {
		return errors.New("the snapshot does not match the checksum etcd gave it")
	}
	if err = f.Truncate(size - sha256.Size); err != nil {
		return fmt.Errorf("taking the checksum off the snapshot: %w", err)
	}
	return nil
}

// RKE2's and k3s's restore refuses a snapshot without the checksum.
func appendEtcdChecksum(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDWR, snapshotFileMode) //nolint:gosec // the controller's own file of the snapshot
	if err != nil {
		return "", fmt.Errorf("reading the snapshot: %w", err)
	}
	db, whole := sha256.New(), sha256.New()
	if _, err = io.Copy(io.MultiWriter(db, whole), f); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("reading the snapshot: %w", err)
	}
	sum := db.Sum(nil)
	whole.Write(sum)
	_, err = f.Write(sum)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("ending the snapshot with its checksum: %w", err)
	}
	return hex.EncodeToString(whole.Sum(nil)), nil
}

func bumpEtcdRevision(path string, by uint64) error {
	db, err := bolt.Open(path, snapshotFileMode, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return fmt.Errorf("opening the snapshot as etcd's database: %w", err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		keys, meta := tx.Bucket(etcdKeyBucket), tx.Bucket(etcdMetaBucket)
		if keys == nil || meta == nil {
			return errors.New("the snapshot is no etcd database")
		}
		latest, _ := keys.Cursor().Last()
		if len(latest) < etcdRevisionLen {
			return errEtcdSnapshotNoRevs
		}
		rev := make([]byte, etcdRevisionLen)
		binary.BigEndian.PutUint64(rev, binary.BigEndian.Uint64(latest)+by)
		rev[8] = '_'
		return errors.Join(keys.Put(rev, []byte{}), meta.Put(etcdScheduledCompact, rev))
	})
	if err = errors.Join(err, db.Close()); err != nil {
		return fmt.Errorf("moving the snapshot's revision on: %w", err)
	}
	return nil
}

const scratchSnapshotPattern = "etcd-snapshot-*.db"
