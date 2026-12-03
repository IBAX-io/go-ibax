/*---------------------------------------------------------------------------------------------
 *  Copyright (c) IBAX. All rights reserved.
 *  See LICENSE in the project root for license information.
 *--------------------------------------------------------------------------------------------*/

package cmd

import (
	"fmt"
	"path/filepath"

	"github.com/IBAX-io/go-ibax/packages/common/crypto"
	"github.com/IBAX-io/go-ibax/packages/conf"
	"github.com/IBAX-io/go-ibax/packages/consts"

	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// configCmd represents the config command
var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Initial config generation",
	Run: func(cmd *cobra.Command, args []string) {
		// Error omitted because we have default flag value
		configPath, _ := cmd.Flags().GetString("path")

		err := conf.FillRuntimePaths()
		if err != nil {
			log.WithError(err).Fatal("Filling config")
		}

		if configPath == "" {
			configPath = filepath.Join(conf.Config.DirPathConf.DataDir, consts.DefaultConfigFile)
		}
		err = viper.Unmarshal(&conf.Config)
		if err != nil {
			log.WithError(err).Fatal("Marshalling config to global struct variable")
		}

		err = conf.SaveConfig(configPath)
		if err != nil {
			log.WithError(err).Fatal("Saving config")
		}
		log.Infof("Config is saved to %s", configPath)
	},
}

func init() {

	cmdFlags := configCmd.Flags()
	// Command flags
	cmdFlags.String("path", "", "Generate config to (default dataDir/config.toml)")

	// Etc
	cmdFlags.StringVar(&conf.Config.DirPathConf.PidFilePath, "pid", "",
		fmt.Sprintf("ibax pid file name (default dataDir/%s)", consts.DefaultPidFilename),
	)
	cmdFlags.StringVar(&conf.Config.DirPathConf.LockFilePath, "lock", "",
		fmt.Sprintf("ibax lock file name (default dataDir/%s)", consts.DefaultLockFilename),
	)
	cmdFlags.StringVar(&conf.Config.DirPathConf.KeysDir, "keysDir", "", "Keys directory (default dataDir)")
	cmdFlags.StringVar(&conf.Config.DirPathConf.DataDir, "dataDir", "", "Data directory (default cwd/data)")
	cmdFlags.StringVar(&conf.Config.DirPathConf.TempDir, "tempDir", "", "Temporary directory (default temporary directory of OS)")
	cmdFlags.StringVar(&conf.Config.DirPathConf.FirstBlockPath, "firstBlock", "", "First block path (default dataDir/1block)")

	// tls
	cmdFlags.BoolVar(&conf.Config.TLSConf.Enabled, "tlsEnable", false, "Enable https")
	cmdFlags.StringVar(&conf.Config.TLSConf.TLSCert, "tlsCert", "", "Filepath to the fullchain of certificates")
	cmdFlags.StringVar(&conf.Config.TLSConf.TLSKey, "tlsKey", "", "Filepath to the private key")

	//Bootstrap
	cmdFlags.StringSliceVar(&conf.Config.BootNodes.NodesAddr, "bootNodes", []string{}, "List of addresses for downloading blockchain")

	//LocalConf
	cmdFlags.Int64Var(&conf.Config.LocalConf.MaxPageGenerationTime, "mpgt", 3000, "Max page generation time in ms")
	cmdFlags.Int64Var(&conf.Config.LocalConf.HTTPServerMaxBodySize, "mbs", 1<<20, "Max server body size in byte")
	cmdFlags.Int64Var(&conf.Config.LocalConf.NetworkID, "networkID", 1, "Network ID")
	cmdFlags.StringVar(&conf.Config.LocalConf.TimeSource, "timeSource", "", "NTP server, host:port, a validator of a chain of the BFT consensus checks its clock against; empty checks nothing and sends nothing out")
	cmdFlags.StringVar(&conf.Config.LocalConf.RunNodeMode, "runMode", consts.NoneCLB, "running node mode, example NONE|CLB|CLBMaster|SubNode")

	// TCP Server
	cmdFlags.StringVar(&conf.Config.TCPServer.Host, "tcpHost", "127.0.0.1", "Node TCP host")
	cmdFlags.IntVar(&conf.Config.TCPServer.Port, "tcpPort", 7078, "Node TCP port")

	// HTTP Server
	cmdFlags.StringVar(&conf.Config.HTTP.Host, "httpHost", "127.0.0.1", "Node HTTP host")
	cmdFlags.IntVar(&conf.Config.HTTP.Port, "httpPort", 7079, "Node HTTP port")

	// JSON-RPC Server
	cmdFlags.BoolVar(&conf.Config.JsonRPC.Enabled, "jsonRPCEnabled", false, "Node Json-RPC Enabled")
	cmdFlags.StringVar(&conf.Config.JsonRPC.Namespace, "jsonRPCNamespace", "ibax,net", "Node Json-RPC Namespace")

	// DB
	cmdFlags.StringVar(&conf.Config.DB.Host, "dbHost", "127.0.0.1", "DB host")
	cmdFlags.IntVar(&conf.Config.DB.Port, "dbPort", 5432, "DB port")
	cmdFlags.StringVar(&conf.Config.DB.Name, "dbName", "ibax", "DB name")
	cmdFlags.StringVar(&conf.Config.DB.User, "dbUser", "postgres", "DB username")
	cmdFlags.StringVar(&conf.Config.DB.Password, "dbPassword", "123456", "DB password")
	cmdFlags.IntVar(&conf.Config.DB.LockTimeout, "dbLockTimeout", 5000, "DB lock timeout")
	cmdFlags.IntVar(&conf.Config.DB.IdleInTxTimeout, "dbIdleInTxTimeout", 5000, "DB idle tx timeout")
	cmdFlags.IntVar(&conf.Config.DB.MaxIdleConns, "dbMaxIdleConns", 100, "sets the maximum number of idle connections of the pool of the API and the daemons; the blocks run in a pool of their own, of execWorkers+4 connections")
	cmdFlags.IntVar(&conf.Config.DB.MaxOpenConns, "dbMaxOpenConns", 100, "sets the maximum number of open connections to the database")

	//Redis
	cmdFlags.BoolVar(&conf.Config.Redis.Enable, "redisEnable", false, "enable redis")
	cmdFlags.StringVar(&conf.Config.Redis.Host, "redisHost", "localhost", "redis host")
	cmdFlags.IntVar(&conf.Config.Redis.Port, "redisPort", 6379, "redis port")
	cmdFlags.IntVar(&conf.Config.Redis.DbName, "redisDb", 0, "redis db")
	cmdFlags.StringVar(&conf.Config.Redis.Password, "redisPassword", "123456", "redis password")

	// Metrics
	cmdFlags.StringVar(&conf.Config.Metrics.Listen, "metricsListen", "", "loopback host:port serving the Prometheus metrics at /metrics and the Go profiler at /debug/pprof/; empty serves nothing")

	// Centrifugo
	cmdFlags.StringVar(&conf.Config.Centrifugo.URL, "centUrl", "", "Centrifugo server HTTP address, which pushes the counts of notifications to clients; empty pushes nothing")
	cmdFlags.StringVar(&conf.Config.Centrifugo.Secret, "centSecret", "", "Centrifugo token HMAC secret, required with --centUrl")
	cmdFlags.StringVar(&conf.Config.Centrifugo.Key, "centKey", "", "Centrifugo HTTP API key, required with --centUrl")

	// Log
	cmdFlags.StringVar(&conf.Config.Log.LogTo, "logTo", "stdout", "Send logs to stdout|(filename)|syslog")
	cmdFlags.StringVar(&conf.Config.Log.LogLevel, "logLevel", "ERROR", "Log verbosity (DEBUG | INFO | WARN | ERROR)")
	cmdFlags.StringVar(&conf.Config.Log.LogFormat, "logFormat", "text", "log format, could be text|json")
	cmdFlags.StringVar(&conf.Config.Log.Syslog.Facility, "syslogFacility", "kern", "syslog facility")
	cmdFlags.StringVar(&conf.Config.Log.Syslog.Tag, "syslogTag", "go-ibax", "syslog program tag")

	// Storage
	cmdFlags.BoolVar(&conf.Config.Storage.Archive, "archive", false, "Keep the rows out of the window of the chain, for the API and the synchronization (archive node)")

	// TxPool
	cmdFlags.IntVar(&conf.Config.TxPool.MaxCount, "txPoolCount", 0, "Transactions the node keeps in memory for the blocks to come; 0 takes 100000")
	cmdFlags.Int64Var(&conf.Config.TxPool.MaxBytes, "txPoolBytes", 0, "Bytes of the transactions the node keeps in memory; 0 takes 256 MiB")
	cmdFlags.IntVar(&conf.Config.TxPool.MaxPerKey, "txPoolPerKey", 0, "Transactions of an account the node keeps in memory; 0 takes 4096")
	cmdFlags.IntVar(&conf.Config.TxPool.ReserveCount, "txPoolReserveCount", 0, "Transactions of the node and evidences of validators it keeps beyond txPoolCount; 0 takes 1024")
	cmdFlags.Int64Var(&conf.Config.TxPool.ReserveBytes, "txPoolReserveBytes", 0, "Bytes of the transactions of the node and evidences of validators beyond txPoolBytes; 0 takes 16 MiB")
	cmdFlags.IntVar(&conf.Config.TxPool.BadMinutes, "txBadMinutes", 0, "Minutes the node answers the status of a transaction it refused; 0 takes 60")

	// Exec
	cmdFlags.IntVar(&conf.Config.Exec.Workers, "execWorkers", 0, "Workers running the transactions of a block in parallel; 0 takes the CPUs, 1 runs them in order")
	cmdFlags.IntVar(&conf.Config.Exec.GCPercent, "gcPercent", 0, "GOGC of the node; 0 takes 400, the variable GOGC wins")
	cmdFlags.Int64Var(&conf.Config.Exec.MemoryLimitMiB, "memoryLimitMiB", 0, "Soft limit of the memory of the node in MiB; 0 sets none, the variable GOMEMLIMIT wins")

	// TokenMovement
	cmdFlags.StringVar(&conf.Config.TokenMovement.Host, "tmovHost", "", "Token movement host")
	cmdFlags.IntVar(&conf.Config.TokenMovement.Port, "tmovPort", 0, "Token movement port")
	cmdFlags.StringVar(&conf.Config.TokenMovement.Username, "tmovUser", "", "Token movement username")
	cmdFlags.StringVar(&conf.Config.TokenMovement.Password, "tmovPw", "", "Token movement password")
	cmdFlags.StringVar(&conf.Config.TokenMovement.To, "tmovTo", "", "Token movement to field")
	cmdFlags.StringVar(&conf.Config.TokenMovement.From, "tmovFrom", "", "Token movement from field")
	cmdFlags.StringVar(&conf.Config.TokenMovement.Subject, "tmovSubj", "", "Token movement subject")

	cmdFlags.IntVar(&conf.Config.BanKey.BadTime, "badTime", 5, "Period for bad tx (minutes)")
	cmdFlags.IntVar(&conf.Config.BanKey.BanTime, "banTime", 15, "Ban time in minutes")
	cmdFlags.IntVar(&conf.Config.BanKey.BadTx, "badTx", 5, "Maximum bad tx during badTime minutes")

	// CryptoSettings
	cmdFlags.StringVar(&conf.Config.CryptoSettings.Hasher, "hasher", crypto.HashAlgo_SHA256.String(), fmt.Sprintf("Hash algorithm of the network (%s | %s | %s | %s | %s | %s); RSA account keys need a SHA-2 or SHA3-256 hash", crypto.HashAlgo_SHA256, crypto.HashAlgo_SHA384, crypto.HashAlgo_SHA512, crypto.HashAlgo_SHA3_256, crypto.HashAlgo_KECCAK256, crypto.HashAlgo_SM3))
	cmdFlags.StringVar(&conf.Config.CryptoSettings.Cryptoer, "cryptoer", crypto.AsymAlgo_MLDSA65.String(), fmt.Sprintf("Algorithm of the node keys (%s | %s | %s | %s | %s); the first block records it, and a node of another one refuses the network", crypto.AsymAlgo_MLDSA65, crypto.AsymAlgo_MLDSA87, crypto.AsymAlgo_ECC_P256, crypto.AsymAlgo_ECC_Secp256k1, crypto.AsymAlgo_SM2))

	viper.BindPFlags(configCmd.PersistentFlags())
}
