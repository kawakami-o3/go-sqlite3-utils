/*
** sqlite3-steps: runs prepared statements step by step, interleaved, on
** one connection, so that tests can compare what this package does when
** one statement runs while another is stepped (which the sqlite3 shell
** cannot do). scripts/build-sqlite.sh builds it with the shell's compile
** options, next to the shell.
**
**   sqlite3-steps DATABASE < SCRIPT
**
** Each line of SCRIPT is a command; the output has one line per result:
**
**   prepare NAME SQL   NAME prepared, or "NAME error: MSG"
**   step NAME          "NAME row: V|V|...", "NAME done" or "NAME error: MSG"
**   reset NAME         "NAME reset" or "NAME reset error: MSG"
**   finalize NAME      nothing
**   exec SQL           "exec error: MSG" on error, else nothing
**   options            the compile options, one per line
**
** Values print as NULL, the integer, the text, x'HEX' for a blob, and
** %!.15g for a real.
*/
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "sqlite3.h"

#define MAX_STMT 16

static struct {
  char name[32];
  sqlite3_stmt *stmt;
} aStmt[MAX_STMT];

static sqlite3_stmt **lookup(const char *zName, int create){
  int i, iFree = -1;
  for(i=0; i<MAX_STMT; i++){
    if( aStmt[i].stmt && strcmp(aStmt[i].name, zName)==0 ) return &aStmt[i].stmt;
    if( aStmt[i].stmt==0 && iFree<0 ) iFree = i;
  }
  if( !create || iFree<0 || strlen(zName)>=sizeof(aStmt[0].name) ) return 0;
  strcpy(aStmt[iFree].name, zName);
  return &aStmt[iFree].stmt;
}

static void printValue(sqlite3_stmt *p, int i){
  int j, n;
  const unsigned char *b;
  char zBuf[64];
  switch( sqlite3_column_type(p, i) ){
    case SQLITE_NULL:    fputs("NULL", stdout); break;
    case SQLITE_INTEGER: printf("%lld", sqlite3_column_int64(p, i)); break;
    case SQLITE_FLOAT:
      sqlite3_snprintf(sizeof(zBuf), zBuf, "%!.15g", sqlite3_column_double(p, i));
      fputs(zBuf, stdout);
      break;
    case SQLITE_TEXT:    fputs((const char*)sqlite3_column_text(p, i), stdout); break;
    default:
      b = sqlite3_column_blob(p, i);
      n = sqlite3_column_bytes(p, i);
      fputs("x'", stdout);
      for(j=0; j<n; j++) printf("%02x", b[j]);
      fputs("'", stdout);
  }
}

int main(int argc, char **argv){
  sqlite3 *db;
  char zLine[100000];
  if( argc!=2 ){
    fprintf(stderr, "usage: %s DATABASE < SCRIPT\n", argv[0]);
    return 2;
  }
  if( sqlite3_open(argv[1], &db)!=SQLITE_OK ){
    fprintf(stderr, "open %s: %s\n", argv[1], sqlite3_errmsg(db));
    return 1;
  }
  while( fgets(zLine, sizeof(zLine), stdin) ){
    char *zCmd = zLine, *zArg, *zRest;
    sqlite3_stmt **pp;
    size_t n = strlen(zLine);
    if( n>0 && zLine[n-1]=='\n' ) zLine[--n] = 0;
    zArg = strchr(zCmd, ' ');
    if( zArg ) *(zArg++) = 0; else zArg = zCmd + n;
    if( strcmp(zCmd, "exec")==0 ){
      char *zErr = 0;
      if( sqlite3_exec(db, zArg, 0, 0, &zErr)!=SQLITE_OK ){
        printf("exec error: %s\n", zErr);
        sqlite3_free(zErr);
      }
      fflush(stdout);
      continue;
    }
    zRest = strchr(zArg, ' ');
    if( zRest ) *(zRest++) = 0; else zRest = zArg + strlen(zArg);
    if( zCmd[0]==0 ){
      continue;
    }else if( strcmp(zCmd, "prepare")==0 ){
      pp = lookup(zArg, 1);
      if( pp==0 ){ fprintf(stderr, "bad name %s\n", zArg); return 2; }
      if( sqlite3_prepare_v2(db, zRest, -1, pp, 0)!=SQLITE_OK ){
        printf("%s error: %s\n", zArg, sqlite3_errmsg(db));
        *pp = 0;
      }else{
        printf("%s prepared\n", zArg);
      }
    }else if( strcmp(zCmd, "step")==0 || strcmp(zCmd, "reset")==0
           || strcmp(zCmd, "finalize")==0 ){
      int rc;
      pp = lookup(zArg, 0);
      if( pp==0 ){ fprintf(stderr, "no statement %s\n", zArg); return 2; }
      if( zCmd[0]=='f' ){
        sqlite3_finalize(*pp);
        *pp = 0;
      }else if( zCmd[0]=='r' ){
        if( sqlite3_reset(*pp)==SQLITE_OK ){
          printf("%s reset\n", zArg);
        }else{
          printf("%s reset error: %s\n", zArg, sqlite3_errmsg(db));
        }
      }else if( (rc = sqlite3_step(*pp))==SQLITE_ROW ){
        int i, nCol = sqlite3_column_count(*pp);
        printf("%s row: ", zArg);
        for(i=0; i<nCol; i++){
          if( i ) fputs("|", stdout);
          printValue(*pp, i);
        }
        fputs("\n", stdout);
      }else if( rc==SQLITE_DONE ){
        printf("%s done\n", zArg);
      }else{
        printf("%s error: %s\n", zArg, sqlite3_errmsg(db));
      }
    }else if( strcmp(zCmd, "options")==0 ){
      const char *z;
      int i;
      for(i=0; (z = sqlite3_compileoption_get(i))!=0; i++) printf("%s\n", z);
    }else{
      fprintf(stderr, "unknown command %s\n", zCmd);
      return 2;
    }
    fflush(stdout);
  }
  {
    int i;
    for(i=0; i<MAX_STMT; i++) sqlite3_finalize(aStmt[i].stmt);
  }
  return sqlite3_close(db)==SQLITE_OK ? 0 : 1;
}
