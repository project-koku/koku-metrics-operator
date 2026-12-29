//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package collector

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
)

var errDamagedReport = errors.New("damaged report")

// writeReport replaces one complete interval. An existing report that cannot be
// parsed is set aside, because retrying against it would fail forever.
func writeReport(dir, name string, template csvStruct, rows mappedCSVStruct) error {
	err := replaceInterval(dir, name, template, rows)
	if !errors.Is(err, errDamagedReport) {
		return err
	}
	path := filepath.Join(dir, name)
	log.Error(err, "setting aside damaged report and starting a new one", "filename", path)
	if err := dirconfig.QuarantineReport(path); err != nil {
		return err
	}
	return replaceInterval(dir, name, template, rows)
}

// replaceInterval rewrites the report with one interval replaced, including resources
// that disappeared on retry. The template identifies the interval even when the new
// result is empty.
func replaceInterval(dir, name string, template csvStruct, rows mappedCSVStruct) error {
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return fmt.Errorf("create reports directory: %w", err)
	}
	if err := removeStaleTempFiles(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	// Keep the temporary file on the same filesystem and out of the packager's *.csv selection.
	tmp, err := os.CreateTemp(dir, "."+name+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary report: %w", err)
	}
	defer os.Remove(tmp.Name())

	err = writeIntervals(tmp, path, template, rows)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return fmt.Errorf("write temporary report: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close temporary report: %w", closeErr)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace report: %w", err)
	}
	// Persist the rename before the controller checkpoints this interval.
	return syncDirectory(dir)
}

// removeStaleTempFiles deletes temporary reports left behind when the operator was
// killed during a rewrite. Reports are written one at a time, so none are in use.
func removeStaleTempFiles(dir string) error {
	stale, err := filepath.Glob(filepath.Join(dir, ".*.csv-*.tmp"))
	if err != nil {
		return fmt.Errorf("find stale temporary reports: %w", err)
	}
	for _, path := range stale {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove stale temporary report: %w", err)
		}
	}
	return nil
}

func syncDirectory(dir string) error {
	parent, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open reports directory: %w", err)
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil && !isSyncUnsupported(err) {
		return fmt.Errorf("sync reports directory: %w", err)
	}
	return nil
}

// isSyncUnsupported reports whether the filesystem cannot sync a directory, as
// opposed to a sync that was attempted and failed.
func isSyncUnsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported)
}

func writeIntervals(dst io.Writer, path string, template csvStruct, rows mappedCSVStruct) error {
	writer := csv.NewWriter(dst)
	header := template.csvHeader()
	if err := writer.Write(header); err != nil {
		return err
	}
	src, err := os.Open(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if src != nil {
		defer src.Close()
		reader := csv.NewReader(src)
		reader.ReuseRecord = true
		existing, err := reader.Read()
		if err != nil && err != io.EOF {
			return readError(err)
		}
		if err == nil && !slices.Equal(existing, header) {
			return fmt.Errorf("%w: unexpected report header", errDamagedReport)
		}

		// The packager derives the manifest range from the first and last rows.
		// Insert the replacement in time order, skipping every old copy.
		interval := template.interval()
		for {
			record, err := reader.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				return readError(err)
			}
			// Each record has the header's field count. UTC dates sort chronologically.
			order := slices.Compare(record[:len(interval)], interval)
			if order == 0 {
				continue
			}
			if order > 0 && len(rows) > 0 {
				if err := writeRows(writer, rows); err != nil {
					return err
				}
				rows = nil
			}
			if err := writer.Write(record); err != nil {
				return err
			}
		}
	}
	if err := writeRows(writer, rows); err != nil {
		return err
	}
	writer.Flush()
	return writer.Error()
}

// readError marks malformed CSV as damaged. I/O errors are returned as they are,
// because the report itself may be intact.
func readError(err error) error {
	var parseErr *csv.ParseError
	if errors.As(err, &parseErr) {
		return fmt.Errorf("%w: %w", errDamagedReport, err)
	}
	return fmt.Errorf("read existing report: %w", err)
}

func writeRows(writer *csv.Writer, rows mappedCSVStruct) error {
	for _, row := range rows {
		if err := writer.Write(row.csvRow()); err != nil {
			return err
		}
	}
	return nil
}
