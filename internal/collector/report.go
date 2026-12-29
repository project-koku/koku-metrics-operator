//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package collector

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// writeReport replaces one complete interval, including resources that disappeared
// on retry. The template identifies the interval even when the new result is empty.
func writeReport(dir, name string, template csvStruct, rows mappedCSVStruct) error {
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return fmt.Errorf("create reports directory: %w", err)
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
	parent, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open reports directory: %w", err)
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync reports directory: %w", err)
	}
	return nil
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
			return err
		}
		if err == nil && !slices.Equal(existing, header) {
			return fmt.Errorf("unexpected report header")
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
				return fmt.Errorf("read existing report: %w", err)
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

func writeRows(writer *csv.Writer, rows mappedCSVStruct) error {
	for _, row := range rows {
		if err := writer.Write(row.csvRow()); err != nil {
			return err
		}
	}
	return nil
}
