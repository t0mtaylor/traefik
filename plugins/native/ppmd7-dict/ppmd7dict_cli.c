/* Extended Ppmd7 CLI: adds dict-primed encp/decp.
   encp/decp self-frame: [8B LE uncompressed-len][raw payload ppmd stream].
   Usage: cli enc|dec   order memMB in out
          cli encp|decp order memMB dict in out
          cli decpx      order memMB dict in out   decp that also refuses trailing bytes (exit 4): the
                                                    exact-consume rule of 0x28 layout 3 / BOOM TINY
*/
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>
#include "boom_ppmd7.h"

int ppmd7_encode_primed(unsigned, unsigned, const unsigned char*, size_t,
                        const unsigned char*, size_t, unsigned char**, size_t*, size_t);
int ppmd7_decode_primed(unsigned, unsigned, const unsigned char*, size_t,
                        const unsigned char*, size_t, size_t,
                        unsigned char**, size_t*, size_t);
int ppmd7_decode_primed_c(unsigned, unsigned, const unsigned char*, size_t,
                          const unsigned char*, size_t, size_t,
                          unsigned char**, size_t*, size_t, size_t*);

static unsigned char* rf(const char*p,size_t*n){
  FILE*f=fopen(p,"rb"); if(!f){perror(p);exit(2);}
  fseek(f,0,SEEK_END); long s=ftell(f); fseek(f,0,SEEK_SET);
  unsigned char*b=malloc(s?s:1); if(fread(b,1,s,f)!=(size_t)s){perror("read");exit(2);}
  fclose(f); *n=s; return b;
}
static void wf(const char*p,const unsigned char*b,size_t n){
  FILE*f=fopen(p,"wb"); if(!f){perror(p);exit(2);}
  if(fwrite(b,1,n,f)!=n){perror("write");exit(2);} fclose(f);
}
int main(int argc,char**argv){
  if(argc<6){fprintf(stderr,"usage: %s enc|dec order mem in out | encp|decp order mem dict in out\n",argv[0]);return 2;}
  const char*mode=argv[1];
  unsigned order=atoi(argv[2]); size_t mem=(size_t)atoi(argv[3])*1024*1024;
  unsigned char*out=NULL; size_t outn=0;
  if(!strcmp(mode,"enc")||!strcmp(mode,"dec")){
    if(argc!=6){fprintf(stderr,"enc/dec need: order mem in out\n");return 2;}
    size_t n; unsigned char*in=rf(argv[4],&n);
    if(!strcmp(mode,"enc")){
      if(ppmd7_encode_alloc(order,mem,in,n,&out,&outn,0)){fprintf(stderr,"enc fail\n");return 1;}
      unsigned char hdr[8]; uint64_t L=n; for(int i=0;i<8;i++)hdr[i]=(L>>(8*i))&0xff;
      unsigned char*buf=malloc(8+outn); memcpy(buf,hdr,8); memcpy(buf+8,out,outn); wf(argv[5],buf,8+outn);
    } else {
      uint64_t L=0; for(int i=0;i<8;i++)L|=((uint64_t)in[i])<<(8*i);
      if(ppmd7_decode_alloc(order,mem,in+8,n-8,(size_t)L,&out,&outn,(size_t)1<<40)){fprintf(stderr,"dec fail\n");return 1;}
      wf(argv[5],out,outn);
    }
  } else if(!strcmp(mode,"decpx")){
    if(argc!=7){fprintf(stderr,"decpx needs: order mem dict in out\n");return 2;}
    size_t dn; unsigned char*dict=rf(argv[4],&dn);
    size_t n; unsigned char*in=rf(argv[5],&n);
    if(n<8){fprintf(stderr,"decpx: short input\n");return 1;}
    uint64_t L=0; for(int i=0;i<8;i++)L|=((uint64_t)in[i])<<(8*i);
    size_t used=0;
    int r=ppmd7_decode_primed_c(order,mem,dict,dn,in+8,n-8,(size_t)L,&out,&outn,(size_t)1<<40,&used);
    if(r){fprintf(stderr,"decpx fail %d\n",r);return r==-3?3:1;}
    if(used!=n-8){fprintf(stderr,"decpx: trailing bytes after frame (%zu unread)\n",(n-8)-used);return 4;}
    wf(argv[6],out,outn);
  } else if(!strcmp(mode,"encp")||!strcmp(mode,"decp")){
    if(argc!=7){fprintf(stderr,"encp/decp need: order mem dict in out\n");return 2;}
    size_t dn; unsigned char*dict=rf(argv[4],&dn);
    size_t n; unsigned char*in=rf(argv[5],&n);
    if(!strcmp(mode,"encp")){
      if(ppmd7_encode_primed(order,mem,dict,dn,in,n,&out,&outn,0)){fprintf(stderr,"encp fail\n");return 1;}
      unsigned char hdr[8]; uint64_t L=n; for(int i=0;i<8;i++)hdr[i]=(L>>(8*i))&0xff;
      unsigned char*buf=malloc(8+outn); memcpy(buf,hdr,8); memcpy(buf+8,out,outn); wf(argv[6],buf,8+outn);
    } else {
      uint64_t L=0; for(int i=0;i<8;i++)L|=((uint64_t)in[i])<<(8*i);
      int r=ppmd7_decode_primed(order,mem,dict,dn,in+8,n-8,(size_t)L,&out,&outn,(size_t)1<<40);
      if(r){fprintf(stderr,"decp fail %d\n",r);return r==-3?3:1;}
      wf(argv[6],out,outn);
    }
  } else {fprintf(stderr,"bad mode %s\n",mode);return 2;}
  return 0;
}
