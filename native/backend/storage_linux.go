//go:build linux && cgo && linuxservice

package backend

/*
#cgo LDFLAGS: -lsqlite3 -lyaml
#include <sqlite3.h>
#include <yaml.h>
#include <stdlib.h>
#include <string.h>
static char* keyFromYaml(unsigned char *b, size_t n){
 yaml_parser_t p; yaml_document_t d; char *out=NULL;
 if(!yaml_parser_initialize(&p))return NULL;
 yaml_parser_set_input_string(&p,b,n);
 if(yaml_parser_load(&p,&d)){
  yaml_node_t *root=yaml_document_get_root_node(&d);
  if(root && root->type==YAML_MAPPING_NODE){
   for(yaml_node_pair_t *i=root->data.mapping.pairs.start; i<root->data.mapping.pairs.top; i++){
    yaml_node_t *k=yaml_document_get_node(&d,i->key), *v=yaml_document_get_node(&d,i->value);
    if(k->type==YAML_SCALAR_NODE && strcmp((char*)k->data.scalar.value,"secret")==0){
     if(out || v->type!=YAML_SCALAR_NODE || !v->data.scalar.length){free(out);out=NULL;break;}
     out=strdup((char*)v->data.scalar.value);
    }
   }
  }
  yaml_document_delete(&d);
 }
 yaml_parser_delete(&p);return out;
}
static int bindText(sqlite3_stmt *s,int i,const char *v){return sqlite3_bind_text(s,i,v,-1,SQLITE_TRANSIENT);}
*/
import "C"
import (
	"clash-node-autoselect/native/internal/localfile"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type secretCache struct {
	mu     sync.Mutex
	info   os.FileInfo
	secret string
}

func (c *secretCache) get(path string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() {
		c.secret = ""
		return "", authFailed
	}
	if c.secret != "" && c.info != nil && os.SameFile(fi, c.info) && fi.Size() == c.info.Size() && fi.Sys().(*syscall.Stat_t).Ctim == c.info.Sys().(*syscall.Stat_t).Ctim {
		return c.secret, nil
	}
	c.secret = ""
	b, e := localfile.Read(path, 8<<20)
	if e != nil || len(b) == 0 {
		return "", authFailed
	}
	v := C.keyFromYaml((*C.uchar)(unsafe.Pointer(&b[0])), C.size_t(len(b)))
	if v == nil {
		return "", authFailed
	}
	defer C.free(unsafe.Pointer(v))
	end, e := os.Lstat(path)
	if e != nil || !os.SameFile(fi, end) || fi.Sys().(*syscall.Stat_t).Ctim != end.Sys().(*syscall.Stat_t).Ctim {
		return "", authFailed
	}
	c.info = fi
	c.secret = C.GoString(v)
	return c.secret, nil
}

type Store struct {
	mu sync.Mutex
	db *C.sqlite3
}

func openStore(path string) (*Store, error) {
	if fi, e := os.Lstat(path); e == nil && (!fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0) {
		return nil, dbError
	}
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	s := new(Store)
	if C.sqlite3_open_v2(p, &s.db, C.SQLITE_OPEN_CREATE|C.SQLITE_OPEN_READWRITE|C.SQLITE_OPEN_NOFOLLOW, nil) != C.SQLITE_OK {
		s.Close()
		return nil, dbError
	}
	if path != ":memory:" && os.Chmod(path, 0600) != nil {
		s.Close()
		return nil, dbError
	}
	C.sqlite3_busy_timeout(s.db, 1200)
	if s.exec("PRAGMA trusted_schema=OFF; PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA wal_autocheckpoint=128; PRAGMA journal_size_limit=1048576; CREATE TABLE IF NOT EXISTS events(at INTEGER NOT NULL,data TEXT UNIQUE NOT NULL); CREATE INDEX IF NOT EXISTS event_ts ON events(at); CREATE TABLE IF NOT EXISTS rounds(at INTEGER PRIMARY KEY,data TEXT NOT NULL);") != nil {
		s.Close()
		return nil, dbError
	}
	return s, nil
}
func (s *Store) Close() {
	if s.db != nil {
		C.sqlite3_close_v2(s.db)
		s.db = nil
	}
}
func (s *Store) exec(sql string) error {
	q := C.CString(sql)
	defer C.free(unsafe.Pointer(q))
	if C.sqlite3_exec(s.db, q, nil, nil, nil) != 0 {
		return dbError
	}
	return nil
}
func (s *Store) stmt(sql string) (*C.sqlite3_stmt, error) {
	q := C.CString(sql)
	defer C.free(unsafe.Pointer(q))
	var st *C.sqlite3_stmt
	if C.sqlite3_prepare_v2(s.db, q, -1, &st, nil) != 0 {
		return nil, dbError
	}
	return st, nil
}
func (s *Store) append(events []Event, stats any) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exec("BEGIN IMMEDIATE") != nil {
		return dbError
	}
	defer s.exec("ROLLBACK")
	insert := func(table string, at int64, v any) error {
		b, e := json.Marshal(v)
		if e != nil {
			return e
		}
		if len(b) > 524288 {
			return dbError
		}
		st, e := s.stmt("INSERT OR IGNORE INTO " + table + "(at,data) VALUES(?,?)")
		if e != nil {
			return e
		}
		defer C.sqlite3_finalize(st)
		p := C.CString(string(b))
		defer C.free(unsafe.Pointer(p))
		if C.sqlite3_bind_int64(st, 1, C.sqlite3_int64(at)) != 0 || C.bindText(st, 2, p) != 0 || C.sqlite3_step(st) != C.SQLITE_DONE {
			return dbError
		}
		return nil
	}
	for _, e := range events {
		if err := insert("events", e.At, e); err != nil {
			return err
		}
	}
	if stats != nil {
		if e := insert("rounds", time.Now().Unix(), stats); e != nil {
			return e
		}
	}
	return s.exec("DELETE FROM events WHERE at<unixepoch()-604800 OR rowid IN (SELECT rowid FROM events ORDER BY at DESC LIMIT -1 OFFSET 2000); DELETE FROM rounds WHERE at<unixepoch()-1209600 OR rowid IN (SELECT rowid FROM rounds ORDER BY at DESC LIMIT -1 OFFSET 672); COMMIT")
}
func (s *Store) events() ([]Event, error) {
	if s == nil {
		return []Event{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q, e := s.stmt("SELECT data FROM events WHERE at>=unixepoch()-604800 ORDER BY at DESC,rowid DESC LIMIT 500")
	if e != nil {
		return nil, e
	}
	defer C.sqlite3_finalize(q)
	out := []Event{}
	for {
		rc := C.sqlite3_step(q)
		if rc == C.SQLITE_DONE {
			break
		}
		if rc != C.SQLITE_ROW {
			return nil, dbError
		}
		b := C.GoBytes(unsafe.Pointer(C.sqlite3_column_text(q, 0)), C.sqlite3_column_bytes(q, 0))
		var v Event
		if json.Unmarshal(b, &v) != nil {
			return nil, dbError
		}
		out = append(out, v)
	}
	return slices.Clip(out), nil
}

// Only the Linux host reads the controller YAML. Keep its cache per client.
func linuxMihomo(c Config, ro bool) *Mihomo {
	cache := new(secretCache)
	m := newMihomo(c, ro)
	m.credential = func() (string, error) { return cache.get(c.Clash) }
	return m
}
