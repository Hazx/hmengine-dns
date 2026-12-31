// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"hmengine-dns/controller/internal/model"
	"hmengine-dns/controller/internal/platform"
)

func (c *Controller) previewRecordImport(w http.ResponseWriter, r *http.Request, _ session) {
	type importer interface {
		Preview(model.State) (model.RecordImportPreview, error)
	}
	var request struct {
		Node  string   `json:"node"`
		Group string   `json:"group,omitempty"`
		Data  importer `json:"data"`
	}
	request.Data = &model.RecordImport{}
	if r.URL.Path == "/api/blocks/import/preview" {
		request.Data = &model.BlockImport{}
	}
	if r.URL.Path == "/api/common_records/import/preview" {
		request.Data = &model.CommonImport{}
	}
	if err := platform.Decode(w, r, &request); err != nil {
		platform.Error(w, http.StatusBadRequest, err)
		return
	}
	if request.Data == nil {
		platform.Error(w, http.StatusBadRequest, errors.New("导入内容不能为空"))
		return
	}
	node, ok := c.node(request.Node)
	if !ok || !c.isBackend(request.Node) {
		platform.Error(w, http.StatusBadRequest, errors.New("请选择要导入记录的后端"))
		return
	}
	group, target, err := c.managementTarget(r.Context(), node.Name, true, request.Group)
	if err != nil {
		platform.Error(w, 503, err)
		return
	}
	node = target
	setManagementHeaders(w, group)
	code, raw, err := c.call(r.Context(), node, http.MethodGet, "/api/state", nil, nil)
	var state model.State
	if err != nil || code != http.StatusOK || json.Unmarshal(raw, &state) != nil {
		platform.Error(w, http.StatusBadGateway, errors.New("无法读取后端的当前 DNS 记录"))
		return
	}
	preview, err := request.Data.Preview(state)
	if err != nil {
		platform.Error(w, http.StatusBadRequest, err)
		return
	}
	platform.JSON(w, http.StatusOK, preview)
}
