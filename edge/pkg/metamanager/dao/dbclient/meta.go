/*
Copyright 2025 The KubeEdge Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dbclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"k8s.io/klog/v2"

	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

type MetaService struct {
	db *gorm.DB
}

func NewMetaService() *MetaService {
	return NewMetaServiceWithDB(dao.GetDB())
}

// NewMetaServiceWithDB creates a metadata service using the supplied database.
func NewMetaServiceWithDB(db *gorm.DB) *MetaService {
	return &MetaService{db: db}
}

// SaveMeta saves meta to db
func (s *MetaService) SaveMeta(meta *models.Meta) error {
	err := s.db.Create(meta).Error
	if err == nil || IsNonUniqueNameError(err) {
		return nil
	}
	return err
}

// IsNonUniqueNameError tests if the error is due to a unique constraint violation.
func IsNonUniqueNameError(err error) bool {
	if err == nil {
		return false
	}
	str := err.Error()
	return strings.HasSuffix(str, "are not unique") ||
		strings.Contains(str, "UNIQUE constraint failed") ||
		strings.HasSuffix(str, "constraint failed")
}

// DeleteMetaByKey deletes meta by key
func (s *MetaService) DeleteMetaByKey(key string) error {
	return s.db.Where("key = ?", key).Delete(&models.Meta{}).Error
}

// DeleteMetaByKeyAndPodUID deletes cached metadata only when the Pod UID matches.
func (s *MetaService) DeleteMetaByKeyAndPodUID(key, podUID string) (int64, error) {
	if podUID == "" {
		return 0, nil
	}

	var deleted int64
	// Read and delete in the same transaction so a replacement cannot be
	// deleted based on the UID of an earlier cached Pod.
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var meta models.Meta
		result := tx.Select("value").Where("key = ?", key).Find(&meta)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}

		if PodUIDFromJSON([]byte(meta.Value)) != podUID {
			return nil
		}

		result = tx.Where("key = ?", key).Delete(&models.Meta{})
		deleted = result.RowsAffected
		return result.Error
	})
	if err != nil {
		klog.Errorf("delete pod by key %s and podUID %s failed, err: %v", key, podUID, err)
		return 0, err
	}
	return deleted, nil
}

// PodUIDFromJSON returns the Pod UID when metadata and uid each occur once.
// Missing, malformed, or ambiguous metadata yields an empty UID.
func PodUIDFromJSON(data []byte) string {
	if !json.Valid(data) {
		return ""
	}
	metadata := uniqueJSONMember(data, "metadata")
	var uid string
	if err := json.Unmarshal(uniqueJSONMember(metadata, "uid"), &uid); err != nil {
		return ""
	}
	return uid
}

// uniqueJSONMember returns a member of an already validated JSON object only
// when its name occurs once, using the case folding of Go's JSON decoder.
func uniqueJSONMember(data []byte, name string) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil
	}

	var member json.RawMessage
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil
		}
		if key, ok := token.(string); ok && strings.EqualFold(key, name) {
			if member != nil {
				return nil
			}
			member = value
		}
	}
	return member
}

// UpdateMeta updates a meta entry (all fields)
func (s *MetaService) UpdateMeta(meta *models.Meta) error {
	return s.db.Save(meta).Error
}

// InsertOrUpdate inserts or replaces a meta entry
func (s *MetaService) InsertOrUpdate(meta *models.Meta) error {
	// SQLite syntax
	sql := "INSERT OR REPLACE INTO meta (key, type, value) VALUES (?, ?, ?)"
	return s.db.Exec(sql, meta.Key, meta.Type, meta.Value).Error
}

// UpdateMetaField updates one field
func (s *MetaService) UpdateMetaField(key string, col string, value interface{}) error {
	return s.db.Model(&models.Meta{}).Where("key = ?", key).Update(col, value).Error
}

// UpdateMetaFields updates multiple fields
func (s *MetaService) UpdateMetaFields(key string, cols map[string]interface{}) error {
	return s.db.Model(&models.Meta{}).Where("key = ?", key).Updates(cols).Error
}

// QueryMeta returns only meta values for given key and condition
func (s *MetaService) QueryMeta(key string, condition string) (*[]string, error) {
	var metas []models.Meta
	err := s.db.Where(fmt.Sprintf("%s = ?", key), condition).Find(&metas).Error
	if err != nil {
		return nil, err
	}
	var result []string
	for _, v := range metas {
		result = append(result, v.Value)
	}
	return &result, nil
}

// QueryMetaByKeyPrefix returns meta values whose Key starts with prefix.
// The match is exact and case-sensitive. LIKE is not used because SQLite's
// LIKE ignores ASCII case and treats "%" and "_" in the prefix as wildcards.
func (s *MetaService) QueryMetaByKeyPrefix(prefix string) ([]string, error) {
	var metas []models.Meta
	err := s.db.Where("substr(key, 1, length(?)) = ?", prefix, prefix).Find(&metas).Error
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(metas))
	for _, v := range metas {
		result = append(result, v.Value)
	}
	return result, nil
}

// QueryAllMeta returns all metas for given key and condition
func (s *MetaService) QueryAllMeta(key string, condition string) (*[]models.Meta, error) {
	var metas []models.Meta
	err := s.db.Where(fmt.Sprintf("%s = ?", key), condition).Find(&metas).Error
	if err != nil {
		return nil, err
	}
	return &metas, nil
}
