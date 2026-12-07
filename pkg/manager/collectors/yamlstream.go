package collectors

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v2"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
)

// yamlListSink writes a List page by page. The output is byte-identical to
// yaml.v2 encoding the whole list as one map (keys sorted, "items" as a
// block sequence at column 0), which is what the simulator loads:
//
//	apiVersion: v1
//	items:
//	- ...
//	kind: List
//	metadata: ...
//
// The keys before "items" come from the first page, the keys after it from
// the last one, without the paging fields of the list metadata.
type yamlListSink struct {
	path    string
	started bool // a page with a list was received
	head    []byte
	f       *os.File
	w       *bufio.Writer
	items   int
	tail    map[string]interface{}
}

func newYAMLListSink(path string) *yamlListSink {
	return &yamlListSink{path: path}
}

// sinkFactory returns a factory writing "<dir>/<key>.yaml".
func (c common) sinkFactory(dir string) client.SinkFactory {
	return func(key string) client.ResourceSink {
		return newYAMLListSink(filepath.Join(dir, key+".yaml"))
	}
}

func (s *yamlListSink) Page(obj interface{}) error {
	if obj == nil {
		return nil
	}
	list, ok := obj.(map[string]interface{})
	if !ok {
		return fmt.Errorf("unexpected list type %T", obj)
	}
	if !s.started {
		head := map[string]interface{}{}
		for k, v := range list {
			if k < "items" {
				head[k] = v
			}
		}
		b, err := yamlMapBytes(head)
		if err != nil {
			return err
		}
		s.head, s.started = b, true
	}
	items, _ := list["items"].([]interface{})
	for _, item := range items {
		if s.f == nil {
			if err := s.open(); err != nil {
				return err
			}
			if _, err := s.w.Write(append(s.head, "items:\n"...)); err != nil {
				return err
			}
		}
		b, err := yaml.Marshal([]interface{}{item})
		if err != nil {
			return err
		}
		if _, err := s.w.Write(b); err != nil {
			return err
		}
		s.items++
	}
	s.tail = keysAfterItems(list)
	return nil
}

func (s *yamlListSink) open() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return err
	}
	f, err := os.Create(s.path)
	if err != nil {
		return err
	}
	s.f = f
	s.w = bufio.NewWriterSize(f, 64*1024)
	return nil
}

func keysAfterItems(list map[string]interface{}) map[string]interface{} {
	tail := map[string]interface{}{}
	for k, v := range list {
		if k <= "items" {
			continue
		}
		if k == "metadata" {
			if md, ok := v.(map[string]interface{}); ok {
				clean := make(map[string]interface{}, len(md))
				for mk, mv := range md {
					if mk != "continue" && mk != "remainingItemCount" {
						clean[mk] = mv
					}
				}
				v = clean
			}
		}
		tail[k] = v
	}
	return tail
}

// yamlMapBytes encodes m one key at a time, in the sorted order yaml.v2 uses
// for a whole map.
func yamlMapBytes(m map[string]interface{}) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []byte
	for _, k := range keys {
		b, err := yaml.Marshal(map[string]interface{}{k: m[k]})
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

func (s *yamlListSink) Reset() error {
	if s.f != nil {
		_ = s.f.Close()
		if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	*s = yamlListSink{path: s.path}
	return nil
}

// Close finishes the file. A list whose pages all had no items after the
// module filters is written as "items: []", like yaml.v2 does; a resource
// without any list (no objects at all) writes no file.
func (s *yamlListSink) Close() error {
	if !s.started {
		return nil
	}
	if s.f == nil {
		if err := s.open(); err != nil {
			return err
		}
		if _, err := s.w.Write(append(s.head, "items: []\n"...)); err != nil {
			_ = s.f.Close()
			return err
		}
	}
	defer func() {
		_ = s.f.Close()
		s.f, s.w = nil, nil
	}()
	tail, err := yamlMapBytes(s.tail)
	if err != nil {
		return err
	}
	if _, err := s.w.Write(tail); err != nil {
		return err
	}
	if err := s.w.Flush(); err != nil {
		return err
	}
	return s.f.Sync()
}
