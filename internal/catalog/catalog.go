// SPDX-License-Identifier: AGPL-3.0-only

// Package catalog builds, signs and verifies PlayOS catalog-v1 documents.
package catalog

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/canonical"
)

// Item is one catalog-v1 item.
type Item struct {
	AppID       string `json:"app_id"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	URL         string `json:"url"`
	MinAPI      int    `json:"min_api"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	IconURL     string `json:"icon_url,omitempty"`
}

// Catalog is the parsed catalog-v1 document.
type Catalog struct {
	CatalogVersion int    `json:"catalog_version"`
	StoreID        string `json:"store_id"`
	GeneratedAt    string `json:"generated_at"`
	Items          []Item `json:"items"`
	Signature      string `json:"signature"`
}

// Timestamp formats t in catalog-v1 generated_at form.
func Timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func itemTree(it Item) map[string]any {
	m := map[string]any{
		"app_id":  it.AppID,
		"type":    it.Type,
		"version": it.Version,
		"size":    it.Size,
		"sha256":  it.SHA256,
		"url":     it.URL,
		"min_api": it.MinAPI,
	}
	if it.Name != "" {
		m["name"] = it.Name
	}
	if it.Description != "" {
		m["description"] = it.Description
	}
	if it.IconURL != "" {
		m["icon_url"] = it.IconURL
	}
	return m
}

// BuildSigned builds the canonical signed catalog JSON bytes.
func BuildSigned(storeID, generatedAt string, items []Item, priv ed25519.PrivateKey) ([]byte, string, error) {
	if storeID == "" || generatedAt == "" {
		return nil, "", errors.New("store_id and generated_at are required")
	}
	itemTrees := make([]any, 0, len(items))
	for _, it := range items {
		itemTrees = append(itemTrees, itemTree(it))
	}
	body := map[string]any{
		"catalog_version": 1,
		"store_id":        storeID,
		"generated_at":    generatedAt,
		"items":           itemTrees,
	}
	bodyBytes, err := canonical.JSON(body)
	if err != nil {
		return nil, "", err
	}
	sig := ed25519.Sign(priv, bodyBytes)
	sigB64 := base64.StdEncoding.EncodeToString(sig)
	full := make(map[string]any, len(body)+1)
	for k, v := range body {
		full[k] = v
	}
	full["signature"] = sigB64
	out, err := canonical.JSON(full)
	if err != nil {
		return nil, "", err
	}
	return out, sigB64, nil
}

// SigningBytes returns the canonical bytes covered by the catalog signature
// (the catalog object without the "signature" field).
func SigningBytes(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("catalog must be a JSON object")
	}
	delete(m, "signature")
	return canonical.JSON(m)
}

// Verify validates the catalog JSON and its Ed25519 signature with pub.
func Verify(raw []byte, pub ed25519.PublicKey) (*Catalog, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("invalid catalog JSON: %w", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("catalog must be a JSON object")
	}
	if extra := len(m) - 5; extra != 0 {
		// Required keys: catalog_version, store_id, generated_at, items, signature.
		for _, k := range []string{"catalog_version", "store_id", "generated_at", "items", "signature"} {
			if _, ok := m[k]; !ok {
				return nil, fmt.Errorf("catalog missing field %s", k)
			}
		}
		if len(m) > 5 {
			return nil, errors.New("catalog has unexpected keys")
		}
	}
	sigB64, ok := m["signature"].(string)
	if !ok || sigB64 == "" {
		return nil, errors.New("catalog is unsigned")
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("catalog signature is not valid base64/64 bytes")
	}
	body, err := canonical.JSON(func() map[string]any {
		c := make(map[string]any, len(m))
		for k, val := range m {
			if k != "signature" {
				c[k] = val
			}
		}
		return c
	}())
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(pub, body, sig) {
		return nil, errors.New("catalog signature verification failed")
	}
	var c Catalog
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("catalog decode: %w", err)
	}
	if c.Items == nil {
		c.Items = []Item{}
	}
	return &c, nil
}
