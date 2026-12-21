// Tests exact header authority across framing, plain/compressed readers, and incremental cursors.

package taskslog

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	v4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

func TestDecodeFrame(t *testing.T) {
	t.Parallel()
	t.Run("header authority", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, raw := range []string{
				`{"t":"caic_meta","version":3,"prompt":"p","harness":"future-provider"}`,
			} {
				t.Run(raw, func(t *testing.T) {
					t.Parallel()
					frame, err := DecodeFrame([]byte(raw))
					if err != nil {
						t.Fatal(err)
					}
					meta, ok := frame.Control.(*v4.MetaMessage)
					if !ok || meta.Version != 3 || meta.Prompt != "p" || meta.Harness != "future-provider" {
						t.Fatalf("header = %+v", frame)
					}
					for _, compressed := range []bool{false, true} {
						t.Run(fmt.Sprintf("compressed=%t", compressed), func(t *testing.T) {
							t.Parallel()
							path := writeRawFixture(t, compressed, raw+"\n")
							if _, err := ReadHeader(path); err != nil {
								t.Fatal(err)
							}
							cursor, err := OpenRawCursor(path)
							if err != nil {
								t.Fatal(err)
							}
							t.Cleanup(func() {
								if err := cursor.Close(); err != nil {
									t.Error(err)
								}
							})
							var records int
							for _, err := range cursor.Read(t.Context()) {
								if err != nil {
									t.Fatal(err)
								}
								records++
							}
							if records != 1 {
								t.Fatalf("header records = %d", records)
							}
						})
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, raw := range []string{
				// Member names match case-sensitively, so another case is unknown.
				`{"t":"caic_meta","Version":2,"version":3,"prompt":"p","harness":"future-provider"}`,
				`{"t":"caic_meta","version":3,"Version":3,"prompt":"p","harness":"future-provider"}`,
				`{"t":"caic_meta","version":3,"Version":null,"prompt":"p","harness":"future-provider"}`,
				`{"T":"other","t":"caic_meta","version":3,"prompt":"p","harness":"future-provider"}`,
				`{"t":"caic_meta","T":null,"version":3,"prompt":"p","harness":"future-provider"}`,
				`{"t":"caic_meta","version":3,"Prompt":"p","Harness":"future-provider"}`,
				`{"t":"caic_meta","Version":2,"ver\u0073ion":3,"prompt":"p","harness":"future-provider"}`,
				`{"t":"caic_meta","version":2,"Version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","Version":3,"version":2,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":3,"Version":2,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","Version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":null,"Version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":3.0,"Version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":"3","Version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":999999999999999999999,"Version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":2,"version":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":3,"version":2,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","version":3,"ver\u0073ion":3,"prompt":"p","harness":"claude"}`,
				`{"t":"caic_meta","T":"other","version":3,"prompt":"p","harness":"claude"}`,
				`{"T":"caic_meta","version":3,"prompt":"p","harness":"claude"}`,
				`{"t":null,"T":"caic_meta","version":3,"prompt":"p","harness":"claude"}`,
			} {
				t.Run(raw, func(t *testing.T) {
					t.Parallel()
					if _, err := DecodeFrame([]byte(raw)); err == nil {
						t.Error("invalid header accepted as a frame")
					}
					for _, compressed := range []bool{false, true} {
						t.Run(fmt.Sprintf("compressed=%t", compressed), func(t *testing.T) {
							t.Parallel()
							path := writeRawFixture(t, compressed, raw+"\n")
							if _, err := ReadHeader(path); err == nil {
								t.Error("invalid first header accepted")
							}
							cursor, err := OpenRawCursor(path)
							if err == nil {
								if err := cursor.Close(); err != nil {
									t.Error(err)
								}
								t.Error("invalid cursor authority accepted")
							}
							segmentPath := writeRawFixture(t, compressed, testHeader+"\n"+raw+"\n")
							err = ScanFile(segmentPath, true, func(_ os.FileInfo, scanner *Scanner, _ v4.MetaMessage) error {
								for scanner.Scan() {
								}
								return scanner.Err()
							})
							if err == nil {
								t.Error("invalid segment header accepted")
							}
						})
					}
				})
			}
		})
	})
	t.Run("unmapped repositories", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			frame, err := DecodeFrame([]byte(`{"t":"unmapped_repos","repos":[{"container_path":"/home/user/src/x","branch":"fix","unpushed":2,"at_risk":true}],"ts":12.345}`))
			if err != nil {
				t.Fatal(err)
			}
			got, ok := frame.Control.(*v4.UnmappedReposMessage)
			want := []v4.UnmappedRepo{{ContainerPath: "/home/user/src/x", Branch: "fix", Unpushed: 2, AtRisk: true}}
			if !ok || frame.Kind != v4.KindUnmappedRepos || !slices.Equal(got.Repos, want) {
				t.Fatalf("frame = %+v, want repos %+v", frame, want)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, raw := range []string{
				`{"t":"unmapped_repos","repos":[{"branch":"fix"}]}`,
				`{"t":"unmapped_repos","repos":[],"ts":-1}`,
				`{"t":"unmapped_repos","repos":[],"repo_index":0}`,
			} {
				if _, err := DecodeFrame([]byte(raw)); err == nil {
					t.Errorf("DecodeFrame(%s) accepted an invalid scan", raw)
				}
			}
		})
	})
	t.Run("elided placeholder", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			frame, err := DecodeFrame(elidedRecord)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := frame.Control.(*v4.ElidedMessage); !ok || frame.Kind != v4.KindElided {
				t.Fatalf("frame = %+v, want an elided control", frame)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			if _, err := DecodeFrame([]byte(`{"t":"elided","msg":{}}`)); err == nil {
				t.Fatal("DecodeFrame accepted an elided record carrying a payload")
			}
		})
	})
}

// TestControlFieldAllowed pins the strict frame field allowlist to the
// schemas it guards, in both directions.
func TestControlFieldAllowed(t *testing.T) {
	t.Parallel()
	for kind, spec := range controls {
		// caic_meta fields are validated by the strict owned-schema decoder.
		if kind == v4.KindMeta {
			continue
		}
		names := jsonFields(reflect.TypeOf(spec.newValue()).Elem())
		for name := range names {
			if err := validateControlFields(kind, spec.fields, []string{name}); err != nil {
				t.Errorf("%s rejects schema field %q: %v", kind, name, err)
			}
		}
		for _, name := range spec.fields {
			if _, ok := names[name]; !ok {
				t.Errorf("%s accepts %q, which no schema models", kind, name)
			}
		}
	}
}

// TestEncodeControlKind guards that the encoder writes every schema under a
// kind whose decoder reads that schema back.
func TestEncodeControlKind(t *testing.T) {
	t.Parallel()
	subtypes := map[v4.Kind]v4.SystemSubtype{
		v4.KindContextCleared:      v4.SystemSubtypeContextCleared,
		v4.KindInputDeliveryFailed: v4.SystemSubtypeInputDeliveryFailed,
		v4.KindInputDelivery:       v4.SystemSubtypeInputDeliveryStarted,
	}
	for kind, spec := range controls {
		v := spec.newValue()
		if m, ok := v.(*v4.SystemMessage); ok {
			m.Subtype = subtypes[kind]
		}
		got, err := controlKind(v)
		if err != nil {
			t.Errorf("%s: %v", kind, err)
			continue
		}
		if got != kind && (kind != v4.KindDiffStat || got != v4.KindGitSummary) {
			t.Errorf("%T with kind %s encodes as %s", v, kind, got)
		}
	}
	if _, err := controlKind(&v4.SystemMessage{Subtype: "notice"}); err == nil {
		t.Error("a system notice encoded as a control")
	}
}

// TestDecodeFrameResultAccounting guards the result record's total against
// its per-lifetime partition.
func TestDecodeFrameResultAccounting(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{
			`{"t":"result","state":"purged"}`,
			`{"t":"result","state":"purged","cache_creation_input_tokens":110}`,
			`{"t":"result","state":"purged","cache_creation_input_tokens":110,"cache_writes":[{"ttl_seconds":0,"tokens":10},{"ttl_seconds":3600,"tokens":100}]}`,
		} {
			t.Run(raw, func(t *testing.T) {
				t.Parallel()
				frame, err := DecodeFrame([]byte(raw))
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := frame.Control.(*v4.MetaResultMessage); !ok {
					t.Fatalf("control = %#v", frame.Control)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			raw  string
			want string
		}{
			{`{"t":"result","state":"purged","cache_creation_input_tokens":110,"cache_writes":[{"ttl_seconds":3600,"tokens":100}]}`, "cache writes total 100, want 110"},
			{`{"t":"result","state":"purged","cache_creation_input_tokens":100,"cache_writes":[{"ttl_seconds":3600,"tokens":100},{"ttl_seconds":0,"tokens":10}]}`, "cache writes total 110, want 100"},
			{`{"t":"result","state":"purged","cache_writes":[{"ttl_seconds":3600,"tokens":100}]}`, "cache writes total 100, want 0"},
			{`{"t":"result","state":"purged","cache_creation_input_tokens":-1}`, "negative cache creation tokens"},
			{`{"t":"result","state":"purged","cache_creation_input_tokens":100,"cache_writes":[{"ttl_seconds":3600,"tokens":-100}]}`, "invalid cache write tokens"},
			{`{"t":"result","state":"purged","cache_creation_input_tokens":100,"cache_writes":[{"ttl_seconds":3600,"tokens":9223372036854775807},{"ttl_seconds":0,"tokens":9223372036854775807}]}`, "invalid cache write tokens"},
		} {
			t.Run(tc.want, func(t *testing.T) {
				t.Parallel()
				_, err := DecodeFrame([]byte(tc.raw))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want %q", err, tc.want)
				}
			})
		}
	})
}

// jsonFields returns the JSON names of a control schema, including
// embedded provenance.
func jsonFields(t reflect.Type) map[string]struct{} {
	out := make(map[string]struct{}, t.NumField())
	for f := range t.Fields() {
		if f.Anonymous {
			maps.Copy(out, jsonFields(f.Type))
			continue
		}
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			out[name] = struct{}{}
		}
	}
	return out
}

func TestDecodeFrameProducerTime(t *testing.T) {
	t.Parallel()
	lines := map[v4.Kind]string{
		v4.KindDiffStat:            `{"t":"diff_stat","ts":12.345}`,
		v4.KindExit:                `{"t":"exit","exit_code":1,"ts":12.345}`,
		v4.KindTurnCommitSnapshot:  `{"t":"turn_commit_snapshot","ts":12.345}`,
		v4.KindUnmappedRepos:       `{"t":"unmapped_repos","repos":[],"ts":12.345}`,
		v4.KindSyncActivity:        `{"t":"sync_activity","sync_id":"s","phase":"start","ts":12.345}`,
		v4.KindContextCleared:      `{"t":"context_cleared","subtype":"context_cleared","ts":12.345}`,
		v4.KindInputDeliveryFailed: `{"t":"input_delivery_failed","subtype":"input_delivery_failed","ts":12.345}`,
		v4.KindInputDelivery:       `{"t":"input_delivery","subtype":"input_delivery_started","ts":12.345}`,
		v4.KindUserInput:           `{"t":"user_input","text":"hi","ts":12.345}`,
	}
	// Every control kind whose schema carries a producer time must be covered.
	for kind, spec := range controls {
		if !slices.Contains(spec.fields, "ts") || kind == v4.KindGitSummary {
			continue
		}
		if _, ok := lines[kind]; !ok {
			t.Errorf("control kind %s carries ts but has no case", kind)
		}
	}
	for kind, line := range lines {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			frame, err := DecodeFrame([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			if want := time.UnixMilli(12345); !frame.ProducerTime.Equal(want) {
				t.Errorf("producer time = %v, want %v", frame.ProducerTime, want)
			}
		})
	}
}

// readRelayFixture decodes a file that the Python relay tests also check.
func readRelayFixture(t *testing.T, name string, out any) {
	data, err := fs.ReadFile(os.DirFS("../agent/relay/testdata"), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, out, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeNative(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		var vectors []struct {
			Name           string `json:"name"`
			ObservedUnixNS int64  `json:"observed_unix_ns"`
			ProducerUnixMS int64  `json:"producer_unix_ms"`
			NativeBytes    string `json:"native_bytes"`
			RecordBytes    string `json:"record_bytes"`
		}
		readRelayFixture(t, "native_records.json", &vectors)
		if len(vectors) == 0 {
			t.Fatal("no vectors")
		}
		for _, tc := range vectors {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				for _, kind := range []v4.Kind{v4.KindAgent, v4.KindInput} {
					record, err := EncodeNative(kind, time.Unix(0, tc.ObservedUnixNS), []byte(tc.NativeBytes))
					if err != nil {
						t.Fatal(err)
					}
					// The relay writes both directions as agent records.
					want := strings.Replace(tc.RecordBytes, `"t":"agent"`, `"t":"`+string(kind)+`"`, 1)
					if got := string(record) + "\n"; got != want {
						t.Fatalf("record = %q, want %q", got, want)
					}
					frame, err := DecodeFrame(record)
					if err != nil {
						t.Fatal(err)
					}
					if frame.Kind != kind || string(frame.Native) != tc.NativeBytes || frame.ProducerTime.UnixMilli() != tc.ProducerUnixMS {
						t.Fatalf("frame = %+v", frame)
					}
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		if _, err := EncodeNative(v4.KindExit, time.Unix(1, 0), []byte("true")); err == nil {
			t.Error("accepted a control kind")
		}
		for _, at := range []time.Time{{}, time.Unix(0, 0), time.Unix(0, 499_999), time.Unix(-1, 0)} {
			if _, err := EncodeNative(v4.KindInput, at, []byte("true")); err == nil {
				t.Errorf("accepted time %s", at)
			}
		}
	})
}

// TestDecodeFrameRelayControls guards that the Go schemas read every member the
// relay writes in its controls.
func TestDecodeFrameRelayControls(t *testing.T) {
	t.Parallel()
	var vectors []struct {
		Name           string         `json:"name"`
		Token          v4.Kind        `json:"token"`
		Fields         jsontext.Value `json:"fields"`
		ProducerUnixMS int64          `json:"producer_unix_ms"`
		RecordBytes    string         `json:"record_bytes"`
	}
	readRelayFixture(t, "controls.json", &vectors)
	if len(vectors) == 0 {
		t.Fatal("no vectors")
	}
	for _, tc := range vectors {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			frame, err := DecodeFrame([]byte(strings.TrimSuffix(tc.RecordBytes, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			var ms int64
			if !frame.ProducerTime.IsZero() {
				ms = frame.ProducerTime.UnixMilli()
			}
			if frame.Kind != tc.Token || ms != tc.ProducerUnixMS {
				t.Errorf("kind = %s, time = %d, want %s, %d", frame.Kind, ms, tc.Token, tc.ProducerUnixMS)
			}
			// A member the schema dropped or changed is missing here.
			got, err := json.Marshal(frame.Control)
			if err != nil {
				t.Fatal(err)
			}
			want := jsontext.Value(tc.RecordBytes)
			if err := want.Canonicalize(); err != nil {
				t.Fatal(err)
			}
			if err := (*jsontext.Value)(&got).Canonicalize(); err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("decoded %s, want %s", got, want)
			}
		})
	}
}

func TestDecodeFrameRelayStart(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			line     string
			protocol int
		}{
			{`{"t":"relay_start","generation":"g","protocol":2}`, 2},
			{`{"t":"relay_start","generation":"g","protocol":2,"later":{"member":[1]}}`, 2},
			{`{"t":"relay_generation","generation":"g"}`, 1},
		} {
			t.Run(tc.line, func(t *testing.T) {
				t.Parallel()
				frame, err := DecodeFrame([]byte(tc.line))
				if err != nil {
					t.Fatal(err)
				}
				if m, ok := frame.Control.(*v4.RelayStartMessage); !ok || m.Generation != "g" || m.Protocol != tc.protocol {
					t.Fatalf("control = %+v", frame.Control)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, line := range []string{
			`{"t":"relay_start","generation":"","protocol":1}`,
			`{"t":"relay_start","generation":"g"}`,
			`{"t":"relay_start","generation":"g","protocol":-1}`,
			`{"t":"relay_generation","generation":"g","later":1}`,
		} {
			if _, err := DecodeFrame([]byte(line)); err == nil {
				t.Errorf("accepted %s", line)
			}
		}
	})
}
