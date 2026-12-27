package services

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-pg/pg/v10"
	log "github.com/sirupsen/logrus"
	"github.com/urfave/cli"
)

const (
	pgHostFlag            = "postgres-host"
	pgPortFlag            = "postgres-port"
	pgUserFlag            = "postgres-user"
	pgPasswordFlag        = "postgres-password"
	pgDatabaseFlag        = "postgres-database"
	pgSSLFlag             = "postgres-ssl"
	pgSSLCAFlag           = "postgres-ssl-ca"
	pgPoolSizeFlag        = "postgres-pool-size"
	pgMinIdleConnsFlag    = "postgres-min-idle-conns"
	pgMaxConnAgeFlag      = "postgres-max-conn-age"
	pgIdleTimeoutFlag     = "postgres-idle-timeout"
	pgMaxRetriesFlag      = "postgres-max-retries"
	pgMinRetryBackoffFlag = "postgres-min-retry-backoff"
	pgMaxRetryBackoffFlag = "postgres-max-retry-backoff"
	pgTCPUserTimeoutFlag  = "postgres-tcp-user-timeout"
	pgKeepAliveFlag       = "postgres-keepalive"
)

func RegisterPGFlags(f []cli.Flag) []cli.Flag {
	return append(f,
		cli.StringFlag{
			Name:   pgHostFlag,
			Usage:  "postgres host",
			Value:  "",
			EnvVar: "PG_HOST",
		},
		cli.IntFlag{
			Name:   pgPortFlag,
			Usage:  "postgres port",
			Value:  5432,
			EnvVar: "PG_PORT",
		},
		cli.StringFlag{
			Name:   pgUserFlag,
			Usage:  "postgres user",
			Value:  "",
			EnvVar: "PG_USER",
		},
		cli.StringFlag{
			Name:   pgPasswordFlag,
			Usage:  "postgres password",
			Value:  "",
			EnvVar: "PG_PASSWORD",
		},
		cli.StringFlag{
			Name:   pgDatabaseFlag,
			Usage:  "postgres database",
			Value:  "",
			EnvVar: "PG_DATABASE",
		},
		cli.BoolFlag{
			Name:   pgSSLFlag,
			Usage:  "postgres ssl",
			EnvVar: "PG_SSL",
		},
		cli.GenericFlag{
			Name:   pgSSLCAFlag,
			Usage:  "CA certificate(s) of the postgres server, the PEM text itself: turns ssl on and accepts only a server with a certificate from this CA for postgres-host (not set = the server is not checked)",
			Value:  &pgSSLCA{},
			EnvVar: "PG_SSL_CA",
		},
		cli.IntFlag{
			Name:   pgPoolSizeFlag,
			Usage:  "postgres pool size",
			Value:  5,
			EnvVar: "PG_POOL_SIZE",
		},
		cli.IntFlag{
			Name:   pgMinIdleConnsFlag,
			Usage:  "postgres min idle connections",
			Value:  1,
			EnvVar: "PG_MIN_IDLE_CONNS",
		},
		cli.StringFlag{
			Name:   pgMaxConnAgeFlag,
			Usage:  "postgres max connection age (0 = no limit)",
			Value:  "0",
			EnvVar: "PG_MAX_CONN_AGE",
		},
		cli.StringFlag{
			Name:   pgIdleTimeoutFlag,
			Usage:  "postgres idle timeout (0 = no limit)",
			Value:  "0",
			EnvVar: "PG_IDLE_TIMEOUT",
		},
		cli.IntFlag{
			Name:   pgMaxRetriesFlag,
			Usage:  "postgres max retries on transient errors (EOF, timeout)",
			Value:  3,
			EnvVar: "PG_MAX_RETRIES",
		},
		cli.StringFlag{
			Name:   pgMinRetryBackoffFlag,
			Usage:  "postgres min retry backoff",
			Value:  "100ms",
			EnvVar: "PG_MIN_RETRY_BACKOFF",
		},
		cli.StringFlag{
			Name:   pgMaxRetryBackoffFlag,
			Usage:  "postgres max retry backoff",
			Value:  "1s",
			EnvVar: "PG_MAX_RETRY_BACKOFF",
		},
		cli.DurationFlag{
			Name:   pgTCPUserTimeoutFlag,
			Usage:  "drop a postgres connection whose sent data stays unacknowledged this long (TCP_USER_TIMEOUT, Linux; 0 = kernel default, ~15m)",
			Value:  30 * time.Second,
			EnvVar: "PG_TCP_USER_TIMEOUT",
		},
		cli.DurationFlag{
			Name:   pgKeepAliveFlag,
			Usage:  "postgres TCP keepalive idle time and probe interval (0 = go-pg default, 5m)",
			Value:  15 * time.Second,
			EnvVar: "PG_KEEPALIVE",
		},
	)
}

// pgSSLCA is the value of the postgres-ssl-ca flag. It is parsed as a flag so
// that a bad value stops the service at start.
type pgSSLCA struct {
	pool *x509.CertPool
}

func (s *pgSSLCA) Set(v string) error {
	if v == "" {
		return nil
	}
	// Not AppendCertsFromPEM: it is content with one good certificate and skips
	// the broken ones silently. pem.Decode skips them too, hence the count.
	pool, n := x509.NewCertPool(), 0
	for b, rest := pem.Decode([]byte(v)); b != nil; b, rest = pem.Decode(rest) {
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return err
		}
		pool.AddCert(c)
		n++
	}
	if n == 0 || n != strings.Count(v, "-----BEGIN ") {
		return errors.New("no PEM certificate in it, or a broken one (the text of the certificate is expected, not a path)")
	}
	s.pool = pool
	return nil
}

func (s *pgSSLCA) String() string { return "" }

type PG struct {
	host            string
	port            int
	user            string
	password        string
	database        string
	ssl             bool
	sslCA           *x509.CertPool
	poolSize        int
	minIdleConns    int
	maxConnAge      time.Duration
	idleTimeout     time.Duration
	maxRetries      int
	minRetryBackoff time.Duration
	maxRetryBackoff time.Duration
	tcpUserTimeout  time.Duration
	keepAlive       time.Duration
	db              *pg.DB
	mux             sync.Mutex
	inited          bool
}

func NewPG(c *cli.Context) *PG {
	maxConnAge, _ := time.ParseDuration(c.String(pgMaxConnAgeFlag))
	idleTimeout, _ := time.ParseDuration(c.String(pgIdleTimeoutFlag))
	minRetryBackoff, _ := time.ParseDuration(c.String(pgMinRetryBackoffFlag))
	maxRetryBackoff, _ := time.ParseDuration(c.String(pgMaxRetryBackoffFlag))
	var sslCA *x509.CertPool
	if v, ok := c.Generic(pgSSLCAFlag).(*pgSSLCA); ok {
		sslCA = v.pool
	}
	return &PG{
		host:            c.String(pgHostFlag),
		port:            c.Int(pgPortFlag),
		user:            c.String(pgUserFlag),
		password:        c.String(pgPasswordFlag),
		database:        c.String(pgDatabaseFlag),
		ssl:             c.Bool(pgSSLFlag),
		sslCA:           sslCA,
		poolSize:        c.Int(pgPoolSizeFlag),
		minIdleConns:    c.Int(pgMinIdleConnsFlag),
		maxConnAge:      maxConnAge,
		idleTimeout:     idleTimeout,
		maxRetries:      c.Int(pgMaxRetriesFlag),
		minRetryBackoff: minRetryBackoff,
		maxRetryBackoff: maxRetryBackoff,
		tcpUserTimeout:  c.Duration(pgTCPUserTimeoutFlag),
		keepAlive:       c.Duration(pgKeepAliveFlag),
	}
}

func (s *PG) get() *pg.DB {
	if s.host == "" {
		return nil
	}
	opts := &pg.Options{}
	opts.Addr = fmt.Sprintf("%v:%v", s.host, s.port)
	opts.User = s.user
	opts.Password = s.password
	opts.Database = s.database
	opts.PoolSize = s.poolSize
	opts.MinIdleConns = s.minIdleConns
	opts.MaxConnAge = s.maxConnAge
	opts.IdleTimeout = s.idleTimeout
	opts.MaxRetries = s.maxRetries
	opts.MinRetryBackoff = s.minRetryBackoff
	opts.MaxRetryBackoff = s.maxRetryBackoff
	opts.DialTimeout = pgDialTimeout
	opts.Dialer = newPGDialer(opts.DialTimeout, s.keepAlive, s.tcpUserTimeout)
	if s.tcpUserTimeout > 0 && !tcpUserTimeoutSupported {
		log.Warnf("postgres: TCP_USER_TIMEOUT is Linux-only, PG_TCP_USER_TIMEOUT=%v ignored on this OS", s.tcpUserTimeout)
	}
	if s.sslCA != nil {
		opts.TLSConfig = &tls.Config{
			RootCAs:    s.sslCA,
			ServerName: s.host,
		}
	} else if s.ssl {
		log.Warn("postgres: the server's certificate is not checked, set PG_SSL_CA to check it")
		opts.TLSConfig = &tls.Config{
			InsecureSkipVerify: true,
		}
	}
	return pg.Connect(opts)
}

func (s *PG) Get() *pg.DB {
	s.mux.Lock()
	defer s.mux.Unlock()
	if s.inited {
		return s.db
	}
	s.db = s.get()
	s.inited = true
	return s.db
}

func (s *PG) Close() {
	if s.db != nil {
		s.db.Close()
	}
}
