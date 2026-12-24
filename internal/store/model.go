package store

import "time"

// Bucket describes an S3 bucket. Policies are intentionally small: private or
// public-read. Everything else is managed through fnOS gateway authentication.
//
// RootPath is empty for buckets stored inside the app data volume in a
// content-addressed layout. When set, it points at an authorised fnOS folder and
// object keys map to real files below it.
type Bucket struct {
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	Policy   string    `json:"policy"` // private | public-read
	RootPath string    `json:"rootPath,omitempty"`
	// QuotaBytes caps the total object bytes stored in this bucket (0 = unlimited).
	QuotaBytes int64 `json:"quotaBytes,omitempty"`
	// LifecycleDays deletes objects whose ModTime is older than this many days
	// (0 = keep forever). The sweeper runs periodically in the background.
	LifecycleDays int `json:"lifecycleDays,omitempty"`
	// Versioning is "" (never enabled), "Enabled" or "Suspended". Internal
	// (non folder-bound) buckets keep every version; folder-bound buckets are
	// always unversioned.
	Versioning string `json:"versioning,omitempty"`
	// ObjectLockEnabled locks the bucket into versioning; once enabled it
	// cannot be turned off. ObjectLockMode/ObjectLockDays define the default
	// retention applied to new objects (empty mode = no default retention).
	ObjectLockEnabled bool   `json:"objectLockEnabled,omitempty"`
	ObjectLockMode    string `json:"objectLockMode,omitempty"`
	ObjectLockDays    int    `json:"objectLockDays,omitempty"`
	// LifecycleRules holds prefix/tag-based expiration and noncurrent version
	// rules evaluated by the background sweeper alongside LifecycleDays.
	LifecycleRules []LifecycleRule `json:"lifecycleRules,omitempty"`
	// Replication asynchronously mirrors new objects to another bucket in the
	// same node (cross-bucket replication). Cross-site replication is on the
	// roadmap.
	Replication *ReplicationConfig `json:"replication,omitempty"`
	// ReplicationTargets holds additional targets used when a bucket replicates
	// to more than one destination (local buckets and/or remote S3 endpoints).
	ReplicationTargets []ReplicationConfig `json:"replicationTargets,omitempty"`
	// Tenant scopes the bucket to a tenant (empty = default tenant).
	Tenant string `json:"tenant,omitempty"`
}

// ReplicationConfig describes a simple single-rule bucket replication.
type ReplicationConfig struct {
	Enabled                 bool   `json:"enabled"`
	TargetBucket            string `json:"targetBucket"`
	Prefix                  string `json:"prefix,omitempty"`
	DeleteMarkerReplication bool   `json:"deleteMarkerReplication,omitempty"`
	// Remote endpoint enables cross-instance site replication. When Endpoint is
	// set, writes are mirrored over S3 SigV4 to another fnos-oss/RustFS/S3.
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	AccessKey string `json:"accessKey,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
}

// LifecycleRule expires current objects matching Prefix/Tags after
// ExpirationDays, and optionally removes noncurrent versions after
// NoncurrentVersionExpirationDays.
type LifecycleRule struct {
	ID                              string            `json:"id"`
	Prefix                          string            `json:"prefix,omitempty"`
	Tags                            map[string]string `json:"tags,omitempty"`
	ExpirationDays                  int               `json:"expirationDays,omitempty"`
	NoncurrentVersionExpirationDays int               `json:"noncurrentVersionExpirationDays,omitempty"`
	Enabled                         bool              `json:"enabled"`
}

// AuthCredential is the single local administrator credential stored in the
// metadata database. PasswordHash uses PBKDF2-HMAC-SHA256 with a random salt.
type AuthCredential struct {
	Username     string    `json:"username"`
	PasswordHash string    `json:"passwordHash"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type Object struct {
	Key          string            `json:"key"`
	Size         int64             `json:"size"`
	ETag         string            `json:"etag"`
	ModTime      time.Time         `json:"modTime"`
	ContentType  string            `json:"contentType"`
	StorageClass string            `json:"storageClass"`
	Headers      map[string]string `json:"headers,omitempty"`
	UserMeta     map[string]string `json:"userMeta,omitempty"`
	// VersionID is empty for unversioned buckets, "null" for the null version
	// of a bucket that has (or had) versioning enabled, otherwise an opaque
	// server-generated identifier.
	VersionID     string     `json:"versionId,omitempty"`
	DeleteMarker  bool       `json:"deleteMarker,omitempty"`
	RetentionMode string     `json:"retentionMode,omitempty"`
	RetainUntil   *time.Time `json:"retainUntil,omitempty"`
	LegalHold     bool       `json:"legalHold,omitempty"`
	// SSE is the server-side encryption algorithm ("AES256" or empty).
	SSE      string `json:"sse,omitempty"`
	SSEKeyID string `json:"sseKeyId,omitempty"`
	// CustomerKey holds the transient SSE-C key; it is never persisted.
	CustomerKey []byte `json:"-"`
	// Erasure marks objects protected by the single-node 2+1 XOR erasure
	// layout; primary blob plus e0/e1/ep shard files.
	Erasure bool `json:"erasure,omitempty"`
	// Distributed Reed-Solomon erasure metadata.
	ErasureScheme    string `json:"erasureScheme,omitempty"`
	ErasureID        string `json:"erasureId,omitempty"`
	ErasureK         int    `json:"erasureK,omitempty"`
	ErasureM         int    `json:"erasureM,omitempty"`
	ErasureShardSize int    `json:"erasureShardSize,omitempty"`
	ErasureEncSize   int64  `json:"erasureEncSize,omitempty"`
	// WrappedKey holds a data-encryption key wrapped by an external KMS.
	WrappedKey []byte `json:"wrappedKey,omitempty"`
	// Tags holds object tags (x-amz-tagging) used by lifecycle rule filters.
	Tags map[string]string `json:"tags,omitempty"`
}

type Part struct {
	Number  int       `json:"number"`
	Size    int64     `json:"size"`
	ETag    string    `json:"etag"`
	ModTime time.Time `json:"modTime"`
}

type Upload struct {
	Bucket       string            `json:"bucket"`
	Key          string            `json:"key"`
	UploadID     string            `json:"uploadId"`
	Created      time.Time         `json:"created"`
	ContentType  string            `json:"contentType"`
	StorageClass string            `json:"storageClass"`
	Headers      map[string]string `json:"headers,omitempty"`
	UserMeta     map[string]string `json:"userMeta,omitempty"`
	// Object lock settings captured at CreateMultipartUpload time.
	RetentionMode string            `json:"retentionMode,omitempty"`
	RetainUntil   *time.Time        `json:"retainUntil,omitempty"`
	LegalHold     bool              `json:"legalHold,omitempty"`
	SSE           string            `json:"sse,omitempty"`
	SSEKeyID      string            `json:"sseKeyId,omitempty"`
	Tags          map[string]string `json:"tags,omitempty"`
}

type APIKey struct {
	AccessKey string     `json:"accessKey"`
	SecretKey string     `json:"secretKey"`
	Label     string     `json:"label"`
	Created   time.Time  `json:"created"`
	Enabled   bool       `json:"enabled"`
	LastUsed  *time.Time `json:"lastUsed,omitempty"`
	// Buckets restricts the key to the listed buckets. An empty list means all
	// buckets, which keeps keys created before scoped keys existed privileged.
	Buckets  []string `json:"buckets,omitempty"`
	ReadOnly bool     `json:"readOnly,omitempty"`
	// IAM/STS extensions. Tenant scopes keys to buckets of the same tenant
	// (empty means the default tenant). Policy is an inline JSON IAM policy
	// document evaluated for S3 requests; SessionToken/ExpiresAt mark temporary
	// STS credentials; RoleName/Owner record provenance.
	Tenant       string     `json:"tenant,omitempty"`
	Policy       string     `json:"policy,omitempty"`
	Owner        string     `json:"owner,omitempty"`
	RoleName     string     `json:"roleName,omitempty"`
	SessionToken string     `json:"sessionToken,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
}

// IAMUser is a named IAM principal that can own policies and access keys.
type IAMUser struct {
	Name     string    `json:"name"`
	Tenant   string    `json:"tenant,omitempty"`
	Enabled  bool      `json:"enabled"`
	Policies []string  `json:"policies,omitempty"`
	Groups   []string  `json:"groups,omitempty"`
	Created  time.Time `json:"created"`
}

// IAMGroup bundles policies for IAM users.
type IAMGroup struct {
	Name        string    `json:"name"`
	Tenant      string    `json:"tenant,omitempty"`
	Description string    `json:"description,omitempty"`
	Policies    []string  `json:"policies,omitempty"`
	Created     time.Time `json:"created"`
}

// IAMRole is an assumable role producing temporary STS credentials.
type IAMRole struct {
	Name        string    `json:"name"`
	Tenant      string    `json:"tenant,omitempty"`
	Policies    []string  `json:"policies,omitempty"`
	Description string    `json:"description,omitempty"`
	Created     time.Time `json:"created"`
}

// IAMPolicy is a named JSON policy document.
type IAMPolicy struct {
	Name     string    `json:"name"`
	Tenant   string    `json:"tenant,omitempty"`
	Document string    `json:"document"`
	Created  time.Time `json:"created"`
}

// Bucket tenants: empty means the default tenant.

// AllowsBucket reports whether the key may access bucket. An empty scope grants
// every bucket.
func (k APIKey) AllowsBucket(bucket string) bool {
	if len(k.Buckets) == 0 {
		return true
	}
	for _, b := range k.Buckets {
		if b == bucket {
			return true
		}
	}
	return false
}

type Settings struct {
	CORSOrigins    []string `json:"corsOrigins"`
	MaxUploadSize  int64    `json:"maxUploadSize"`
	PublicEndpoint string   `json:"publicEndpoint"`
	// Built-in reverse proxy: an optional HTTPS listener that serves the S3
	// handler directly. Certificates come from fnOS 系统设置 → 证书管理; users
	// choose a domain and a port, never PEM paths.
	ProxyEnabled    bool   `json:"proxyEnabled"`
	ProxyPort       int    `json:"proxyPort"`
	ProxyCertDomain string `json:"proxyCertDomain"`
	// Event webhooks receive asynchronous JSON notifications for every
	// mutating S3 operation. Secret signs the body with HMAC-SHA256.
	EventWebhookURLs   []string `json:"eventWebhookUrls,omitempty"`
	EventWebhookSecret string   `json:"eventWebhookSecret,omitempty"`
	// OpenID Connect single sign-on for the admin console.
	OIDCEnabled      bool     `json:"oidcEnabled,omitempty"`
	OIDCIssuer       string   `json:"oidcIssuer,omitempty"`
	OIDCClientID     string   `json:"oidcClientId,omitempty"`
	OIDCClientSecret string   `json:"oidcClientSecret,omitempty"`
	OIDCRedirectURL  string   `json:"oidcRedirectUrl,omitempty"`
	OIDCScopes       string   `json:"oidcScopes,omitempty"`
	OIDCAdminGroups  []string `json:"oidcAdminGroups,omitempty"`
	OIDCAdminEmails  []string `json:"oidcAdminEmails,omitempty"`
	OIDCButtonLabel  string   `json:"oidcButtonLabel,omitempty"`
	// ErasureParity enables erasure protection for new internal-bucket objects
	// (0 off, >0 on). ErasureMode "rs" selects distributed Reed-Solomon shards
	// (ErasureDataShards + ErasureParityShards, placed on ErasureNodes); the
	// empty mode keeps the legacy 2+1 XOR layout. Missing or corrupt shards are
	// repaired by the background heal scan.
	ErasureParity       int      `json:"erasureParity,omitempty"`
	ErasureMode         string   `json:"erasureMode,omitempty"`
	ErasureDataShards   int      `json:"erasureDataShards,omitempty"`
	ErasureParityShards int      `json:"erasureParityShards,omitempty"`
	ErasureNodes        []string `json:"erasureNodes,omitempty"`
	ErasureToken        string   `json:"erasureToken,omitempty"`
	ExternalKMSEndpoint string   `json:"externalKmsEndpoint,omitempty"`
	ExternalKMSToken    string   `json:"externalKmsToken,omitempty"`
	ExternalKMSKeyID    string   `json:"externalKmsKeyId,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{
		CORSOrigins:   []string{"*"},
		MaxUploadSize: 0, // unlimited
		ProxyPort:     9443,
	}
}

type ListResult struct {
	Objects        []Object
	CommonPrefixes []string
	IsTruncated    bool
	NextMarker     string // last returned key or common prefix (plain text)
	KeyCount       int
}

type Stats struct {
	Buckets      int
	Objects      int64
	Size         int64
	Uploads      int
	StorageFree  uint64
	StorageTotal uint64
}
