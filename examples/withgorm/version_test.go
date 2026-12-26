package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/plugin/optimisticlock"
	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// ovDoc is a row as GORM declares it and ovDocument the same one for LiteORM.
type (
	ovDoc struct {
		ID      uint
		Name    string
		Version optimisticlock.Version
	}
	ovDocument struct {
		ID      int64
		Name    string
		Version int64
	}
	ovPlain struct {
		ID      uint
		Version optimisticlock.Version `gorm:"softDelete:false"`
	}
)

func (ovDoc) TableName() string      { return "withgorm_ov_docs" }
func (ovDocument) TableName() string { return "withgorm_ov_docs" }

func TestGormVersionIsRefused(t *testing.T) {
	_, err := orm.SchemaOfType(reflect.TypeFor[ovDoc]())
	if err == nil || !strings.Contains(err.Error(), "field Version") || !strings.Contains(err.Error(), "optimisticlock.Version") {
		t.Errorf("schema of a model with a version of GORM's plugin: %v, want an error that names it", err)
	}
	if _, err := orm.SchemaOfType(reflect.TypeFor[ovPlain]()); err != nil {
		t.Errorf("with softDelete:false: %v", err)
	}
}

var errStale = errors.New("changed since it was read")

// saveDocument writes d, unless its row has changed since d was read.
func saveDocument(ctx context.Context, docs *orm.Repo[ovDocument], d *ovDocument) error {
	read := d.Version
	d.Version++
	err := docs.Where("version = ?", read).Update(ctx, d)
	if errors.Is(err, liteorm.ErrNoRows) {
		d.Version = read
		return errStale
	}
	return err
}

// Each library notices that the other has changed the row since it was read.
func TestGormVersionShared(t *testing.T) {
	ctx := context.Background()
	open := map[string]func(t *testing.T) (*liteorm.DB, error){
		"sqlite": func(t *testing.T) (*liteorm.DB, error) {
			return sqlite.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
		},
		"postgres": func(t *testing.T) (*liteorm.DB, error) {
			dsn := os.Getenv("LITEORM_PG_DSN")
			if dsn == "" {
				t.Skip("set LITEORM_PG_DSN to run on Postgres")
			}
			return postgres.Open(ctx, dsn)
		},
	}
	for name, open := range open {
		t.Run(name, func(t *testing.T) {
			db, err := open(t)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			g, err := openGORM(db)
			if err != nil {
				t.Fatal(err)
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { _ = g.Migrator().DropTable(&ovDoc{}) })
			must(g.AutoMigrate(&ovDoc{}))
			must(g.Create(&ovDoc{Name: "new"}).Error)
			docs := orm.NewRepo[ovDocument](db)

			read := func() (byGORM ovDoc, byLiteORM ovDocument) {
				t.Helper()
				must(g.First(&byGORM).Error)
				byLiteORM, err := docs.First(ctx)
				must(err)
				if byGORM.Name != byLiteORM.Name || byGORM.Version.Int64 != byLiteORM.Version {
					t.Errorf("gorm reads %+v and orm %+v", byGORM, byLiteORM)
				}
				return byGORM, byLiteORM
			}

			old, d := read()
			d.Name = "by orm"
			must(saveDocument(ctx, docs, &d))
			if res := g.Model(&old).Update("name", "stale"); res.Error != nil || res.RowsAffected != 0 {
				t.Errorf("gorm's stale write changed %d rows, %v; want 0", res.RowsAffected, res.Error)
			}
			fresh, stale := read()
			if stale.Name != "by orm" || stale.Version != 2 {
				t.Errorf("after orm's write: %+v", stale)
			}
			must(g.Model(&fresh).Update("name", "by gorm").Error)
			stale.Name = "stale"
			if err := saveDocument(ctx, docs, &stale); !errors.Is(err, errStale) || stale.Version != 2 {
				t.Errorf("orm's stale write: %v with version %d, want %v and 2", err, stale.Version, errStale)
			}
			if _, now := read(); now.Name != "by gorm" || now.Version != 3 {
				t.Errorf("at the end: %+v, want gorm's row at version 3", now)
			}
		})
	}
}
